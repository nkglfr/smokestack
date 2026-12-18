package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCategoryRetentionConsent(t *testing.T) {
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	s, err := OpenStore(dir)
	must(err)
	cat, err := s.CreateCategory("a", "A", "A", true)
	must(err)
	other, err := s.CreateCategory("b", "B", "B", true)
	must(err)
	params := TargetParams{KeepDays: 7}
	must(s.SetCategoryParams(cat, params))
	now := time.Now().Unix()
	mk := func(slug string, group int64, keep int) int64 {
		t.Helper()
		id, err := s.CreateTarget(&Target{CategoryID: group, Slug: slug, Title: slug, Host: "192.0.2.1", Proto: "icmp", IntervalS: 60, Packets: 10, SpacingMs: 100, TimeoutMs: 1000, Enabled: true, KeepDays: keep})
		must(err)
		for _, tbl := range retentionTiers {
			for _, age := range []int64{1, 30, 400} {
				_, err = s.mxw.Exec(fmt.Sprintf("INSERT INTO %s(target_id,probe_id,bucket,sent,lost,cnt,min_us,max_us,sum_us,sumsq_us,sketch) VALUES(?,1,?,10,0,1,1,1,1,1,?)", tbl), id, now-age*86400, NewSketch().MarshalBinary())
				must(err)
			}
		}
		_, err = s.mxw.Exec("INSERT INTO traceroutes(target_id,probe_id,ts,kind) VALUES(?,1,?,'manual')", id, now-30*86400)
		must(err)
		return id
	}
	count := func(id int64, want int) {
		t.Helper()
		var n int
		must(s.mx.QueryRow("SELECT COUNT(*) FROM roll_1d WHERE target_id=?", id).Scan(&n))
		if n != want {
			t.Fatalf("target %d: %d daily rows, want %d", id, n, want)
		}
	}
	one, two, explicit, archived, moved := mk("one", cat, 0), mk("two", cat, 0), mk("explicit", cat, 60), mk("archived", cat, 0), mk("moved", other, 0)
	must(s.ArchiveTarget(archived))
	// Reopen an older schema with populated settings and no activation field.
	_, err = s.cfg.Exec("DROP TRIGGER reset_category_retention; DROP TRIGGER reset_target_retention; DROP TABLE category_previews; ALTER TABLE targets DROP COLUMN retention_active")
	must(err)
	s.Close()
	s, err = OpenStore(dir)
	must(err)
	defer s.Close()
	for i := 0; i < 3; i++ {
		must(s.SetCategoryParams(cat, params))
	}
	must(s.purgePerTarget(now))
	count(one, 3)
	count(two, 3)
	count(explicit, 2)
	count(archived, 3)
	plan, err := s.categoryRetention(cat, now, "")
	must(err)
	if plan.Token == "" || plan.Targets != 2 || len(plan.Changes) != 6 {
		t.Fatalf("unexpected preview: %+v", plan)
	}
	for i, want := range []int64{0, 2, 4, 4, 4, 2} {
		if plan.Changes[i].Rows != want {
			t.Fatalf("tier %d: %+v", i, plan.Changes)
		}
	}
	if plan.Changes[4].Table != "roll_1d" {
		t.Fatal("daily tier missing")
	}
	must(s.purgePerTarget(now))
	count(one, 3)
	_, err = s.categoryRetention(cat, now, plan.Token)
	must(err)
	count(one, 3)
	target, err := s.TargetByID(moved)
	must(err)
	target.CategoryID = cat
	must(s.UpdateTarget(target))
	if _, err = s.categoryRetention(cat, now, plan.Token); !errors.Is(err, errPreview) {
		t.Fatalf("old preview survived move: %v", err)
	}
	must(s.SetCategoryParams(cat, params))
	must(s.Purge(now))
	count(one, 1)
	count(two, 1)
	count(explicit, 2)
	count(archived, 3)
	count(moved, 3)
	var traces int
	must(s.mx.QueryRow("SELECT COUNT(*) FROM traceroutes WHERE target_id=?", one).Scan(&traces))
	if traces != 0 {
		t.Fatal("expired traceroute retained")
	}
	plan, err = s.categoryRetention(cat, now, "")
	must(err)
	if plan.Targets != 1 {
		t.Fatalf("expected only incoming target, got %d", plan.Targets)
	}
	for i := 0; i < 2; i++ {
		_, err = s.categoryRetention(cat, now, plan.Token)
		must(err)
	}
	must(s.SetCategoryParams(cat, TargetParams{KeepDays: 3}))
	must(s.purgePerTarget(now))
	count(moved, 3)
}

func TestCategoryRetentionAPI(t *testing.T) {
	s, tid := availStore(t)
	tg, err := s.TargetByID(tid)
	if err != nil {
		t.Fatal(err)
	}
	id := tg.CategoryID
	if err := s.SetCategoryParams(id, TargetParams{KeepDays: 7}); err != nil {
		t.Fatal(err)
	}
	a := &API{store: s, token: "test-admin"}
	mux := http.NewServeMux()
	a.Routes(mux)
	url := fmt.Sprintf("/api/v1/admin/categories/%d/retention", id)
	call := func(method, path, body string, admin bool, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if admin {
			req.Header.Set("Authorization", "Bearer test-admin")
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	call("POST", url+"/preview", "", false, 401)
	call("PUT", url, "{}", true, 400)
	call("PUT", url, `{"token":"invalid"}`, true, 409)
	preview := func() string {
		var p categoryPlan
		if err := json.Unmarshal([]byte(call("POST", url+"/preview", "", true, 200)), &p); err != nil || p.Token == "" {
			t.Fatalf("preview %+v: %v", p, err)
		}
		return fmt.Sprintf(`{"token":%q}`, p.Token)
	}
	// Rows that age past the cut between preview and apply change the
	// counts, not the scope, so the approval still holds.
	body := preview()
	if _, err := s.mxw.Exec("INSERT INTO traceroutes(target_id,probe_id,ts,kind) VALUES(?,1,?,'manual')", tid, time.Now().Unix()-30*86400); err != nil {
		t.Fatal(err)
	}
	call("PUT", url, body, false, 401)
	call("PUT", url, body, true, 200)
	call("PUT", url, body, true, 200)
	// A changed duration is a changed scope.
	body = preview()
	if err := s.SetCategoryParams(id, TargetParams{KeepDays: 14}); err != nil {
		t.Fatal(err)
	}
	call("PUT", url, body, true, 409)
	body = preview()
	call("PUT", url, body, true, 200)
	rows, err := s.cfg.Query("SELECT entity_id FROM audit_log WHERE action='retention_apply' ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			t.Fatal(err)
		}
		got = append(got, ref)
	}
	want := []string{
		fmt.Sprintf("%d (1 targets)", id),
		fmt.Sprintf("%d (replay, 0 targets)", id),
		fmt.Sprintf("%d (1 targets)", id),
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("audit entries %q, want %q", got, want)
	}
}

func TestExplicitRetentionSurvivesArchive(t *testing.T) {
	s, tid := availStore(t)
	tg, err := s.TargetByID(tid)
	if err != nil {
		t.Fatal(err)
	}
	tg.KeepDays = 7
	if err = s.UpdateTarget(tg); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err = s.mxw.Exec("INSERT INTO traceroutes(target_id,probe_id,ts,kind) VALUES(?,1,?,'manual')", tid, now-30*86400); err != nil {
		t.Fatal(err)
	}
	if err = s.ArchiveTarget(tid); err != nil {
		t.Fatal(err)
	}
	if err = s.purgePerTarget(now); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = s.mx.QueryRow("SELECT COUNT(*) FROM traceroutes WHERE target_id=?", tid).Scan(&n); err != nil || n != 0 {
		t.Fatalf("archived target kept %d traces past its own limit: %v", n, err)
	}
}

func TestCategoryRetentionRechecksBeforePurge(t *testing.T) {
	s, tid := availStore(t)
	tg, err := s.TargetByID(tid)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if err = s.SetCategoryParams(tg.CategoryID, TargetParams{KeepDays: 7}); err != nil {
		t.Fatal(err)
	}
	p, err := s.categoryRetention(tg.CategoryID, now, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.categoryRetention(tg.CategoryID, now+601, p.Token); !errors.Is(err, errPreview) {
		t.Fatalf("expired token: %v", err)
	}
	p, err = s.categoryRetention(tg.CategoryID, now, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.categoryRetention(tg.CategoryID, now, p.Token); err != nil {
		t.Fatal(err)
	}
	if _, err = s.mxw.Exec("INSERT INTO traceroutes(target_id,probe_id,ts,kind) VALUES(?,1,?,'manual')", tid, now-30*86400); err != nil {
		t.Fatal(err)
	}
	if err = s.ArchiveTarget(tid); err != nil {
		t.Fatal(err)
	}
	if err = s.purgeTargetHistory(tid, now); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = s.mx.QueryRow("SELECT COUNT(*) FROM traceroutes WHERE target_id=?", tid).Scan(&n); err != nil || n != 1 {
		t.Fatalf("archived traces: %d, %v", n, err)
	}
}
