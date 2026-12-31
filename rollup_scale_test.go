package main

import (
	"database/sql"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// The shape of the synthetic instance: every target is measured by every
// probe, one pass of rollupScalePackets packets every rollupScaleInterval
// seconds.
const (
	rollupScaleInterval = 80
	rollupScalePackets  = 20
)

// TestRollupScale times the rollup cascade on a metrics.db filled for a
// given number of target × probe pairs (#157): each stage on its own, then
// one RollupTick. It needs minutes and gigabytes at the sizes where the
// cost shows, so it only runs when ROLLUP_SCALE_DIR names a directory:
//
//	ROLLUP_SCALE_DIR=/var/tmp/rollup ROLLUP_SCALE_TARGETS=100 ROLLUP_SCALE_PROBES=49 \
//	    go test -run TestRollupScale -v -timeout 0 .
//
// An empty directory is filled first. A directory that already holds
// measurements is timed as it is, so a change to the full rebuild can be
// measured on the same data; the clock is fixed for the same reason.
//
// The rows are inserted directly, not through the writer: a rollup driven
// by new measurements would find none here, and needs some recorded with
// RecordBatch before RollupTick.
func TestRollupScale(t *testing.T) {
	dir := os.Getenv("ROLLUP_SCALE_DIR")
	if dir == "" {
		t.Skip("ROLLUP_SCALE_DIR not set")
	}
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Noon, so that no window ends on a day boundary.
	now := int64(1_800_000_000)
	now += 12*3600 - now%86400

	var have int64
	if err := s.mx.QueryRow(`SELECT COUNT(*) FROM samples`).Scan(&have); err != nil {
		t.Fatal(err)
	}
	if have == 0 {
		fillRollupScale(t, s, now,
			rollupScaleEnv(t, "ROLLUP_SCALE_TARGETS", 25),
			rollupScaleEnv(t, "ROLLUP_SCALE_PROBES", 49))
	}
	var pairs int64
	if err := s.mx.QueryRow(
		`SELECT COUNT(*) FROM (SELECT DISTINCT target_id,probe_id FROM samples)`).Scan(&pairs); err != nil {
		t.Fatal(err)
	}

	count := func(table string, from, to int64) int64 {
		var n int64
		if err := s.mx.QueryRow(fmt.Sprintf(
			`SELECT COUNT(*) FROM %s WHERE bucket>=? AND bucket<?`, table), from, to).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// The windows of RollupTick, repeated here to time each stage on its own.
	windows := []int64{2 * 3600, 6 * 3600, 3 * 86400, 3 * 86400}
	var total time.Duration
	for i := 0; i+1 < len(cascade); i++ {
		src, dst := cascade[i], cascade[i+1]
		from, to := now-windows[i], now+dst.secs
		aligned := from - mod(from, dst.secs)
		read := count(src.table, aligned, to)
		start := time.Now()
		if err := s.RollupRange(src.table, dst.table, dst.secs, from, to); err != nil {
			t.Fatal(err)
		}
		took := time.Since(start)
		total += took
		t.Logf("%-8s -> %-8s read %8d rows, rewrote %8d in %s",
			src.table, dst.table, read, count(dst.table, aligned, to), took.Round(time.Millisecond))
	}
	t.Logf("%d pairs: the four stages took %s", pairs, total.Round(time.Millisecond))

	start := time.Now()
	if err := s.RollupTick(now); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d pairs: RollupTick took %s", pairs, time.Since(start).Round(time.Millisecond))

	if fi, err := os.Stat(filepath.Join(dir, "metrics.db")); err == nil {
		t.Logf("metrics.db is %.2f GB", float64(fi.Size())/1e9)
	}
}

func rollupScaleEnv(t *testing.T, name string, def int) int {
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		t.Fatalf("%s=%q is not a positive number", name, v)
	}
	return n
}

// fillRollupScale writes what an instance holds once it has run for a few
// days: every tier filled a little further back than the window RollupTick
// rebuilds in it.
func fillRollupScale(t *testing.T, s *Store, now int64, targets, probes int) {
	rng := rand.New(rand.NewPCG(1, 2))
	tiers := []struct {
		table string
		step  int64 // 0: one row per pass
		span  int64
	}{
		{"samples", 0, 2*3600 + 600},
		{"roll_1m", 60, 6*3600 + 600},
		{"roll_5m", 300, 3*86400 + 3600},
		{"roll_1h", 3600, 3*86400 + 3600},
		{"roll_1d", 86400, 4 * 86400},
	}
	start := time.Now()
	var total int64
	for _, tier := range tiers {
		passes := 1
		if tier.step > rollupScaleInterval {
			passes = int(tier.step / rollupScaleInterval)
		}
		sent := int64(passes * rollupScalePackets)

		// A pool of sketches of the size a row of this tier carries, drawn
		// from at random: building one per row would dominate the fill.
		pool := make([][]byte, 256)
		for i := range pool {
			sk := NewSketch()
			base := 5000 + rng.Float64()*150000
			for j := int64(0); j < min(sent, 4000); j++ {
				sk.Add(base * (1 + rng.NormFloat64()*0.05))
			}
			pool[i] = sk.MarshalBinary()
		}

		// One bucket per pass while the step is shorter than the interval,
		// one per step after that.
		var buckets []int64
		last := int64(-1)
		step := max(tier.step, rollupScaleInterval)
		first := now - tier.span
		for ts := first - mod(first, tier.step); ts < now; ts += step {
			b := ts - mod(ts, tier.step)
			if b != last {
				buckets = append(buckets, b)
				last = b
			}
		}

		insert := fmt.Sprintf(`INSERT OR REPLACE INTO %s(target_id,probe_id,bucket,sent,lost,cnt,
			min_us,max_us,sum_us,sumsq_us,sketch,passes,down) VALUES(?,?,?,?,0,?,5000,9000,?,?,?,?,0)`, tier.table)
		var tx *sql.Tx
		var stmt *sql.Stmt
		begin := func() {
			var err error
			if tx, err = s.mxw.Begin(); err != nil {
				t.Fatal(err)
			}
			if stmt, err = tx.Prepare(insert); err != nil {
				t.Fatal(err)
			}
		}
		commit := func() {
			stmt.Close()
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
		}
		begin()
		n := 0
		for target := 1; target <= targets; target++ {
			for probe := 1; probe <= probes; probe++ {
				for _, b := range buckets {
					if _, err := stmt.Exec(target, probe, b, sent, sent, float64(sent)*7000,
						float64(sent)*49e6, pool[rng.IntN(len(pool))], passes); err != nil {
						t.Fatal(err)
					}
					if n++; n%200000 == 0 {
						commit()
						begin()
					}
				}
			}
		}
		commit()
		total += int64(n)
		t.Logf("filled %-8s with %d rows", tier.table, n)
	}
	if _, err := s.mxw.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	t.Logf("filled %d rows for %d pairs in %s", total, targets*probes, time.Since(start).Round(time.Second))
}
