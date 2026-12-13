package main

import "testing"

func TestSerialProbeBudget(t *testing.T) {
	for _, proto := range []string{"tcp", "udp", "ntp", "http", "ssh", "icmp", "dns"} {
		t.Run(proto, func(t *testing.T) {
			tg := &Target{Proto: proto, Host: "192.0.2.1", Port: 443, IntervalS: 10, Packets: 10, SpacingMs: 200, TimeoutMs: 2000}
			serial := proto != "icmp" && proto != "dns"
			if err := checkTarget(tg); (err != nil) != serial {
				t.Errorf("10 requests at 2s per timeout: %v", err)
			}
			tg.Packets, tg.TimeoutMs = 3, 2500
			if err := checkTarget(tg); err != nil {
				t.Errorf("exactly at the limit: %v", err)
			}
			tg.TimeoutMs++
			if err := checkTarget(tg); serial && err == nil {
				t.Error("accepted a pass over the limit")
			}
			tg.IntervalS, tg.Packets, tg.SpacingMs, tg.TimeoutMs = 60, 20, 500, 2000
			if err := checkTarget(tg); err != nil {
				t.Errorf("shipped defaults: %v", err)
			}
		})
	}
}

func TestSerialBudgetIncludesInheritedTimeout(t *testing.T) {
	s := bdStore(t)
	cat, err := s.CreateCategory("web", "Web", "Web", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetCategoryParams(cat, TargetParams{TimeoutMs: 2000}); err != nil {
		t.Fatal(err)
	}
	tg := &Target{CategoryID: cat, Slug: "web", Title: "Web", Host: "example.org", Proto: "http", IntervalS: 10, Packets: 10, SpacingMs: 200}
	if _, err := s.CreateTarget(tg); err == nil {
		t.Fatal("accepted inherited timeout that cannot fit")
	}
	tg.TimeoutMs = 500
	if _, err := s.CreateTarget(tg); err != nil {
		t.Fatal(err)
	}
}

func TestSerialSpacingAndExistingTargetAdvice(t *testing.T) {
	tg := &Target{Proto: "tcp", Host: "192.0.2.1", Port: 443, IntervalS: 10, Packets: 3, SpacingMs: 3000, TimeoutMs: 1500}
	if got := tg.burstMillis(); got != 7500 {
		t.Fatalf("two gaps plus final timeout: got %d", got)
	}
	if err := checkTarget(tg); err != nil {
		t.Fatal(err)
	}
	tg.SpacingMs++
	if err := checkTarget(tg); err == nil {
		t.Error("accepted oversized gaps")
	}
	tg.Packets, tg.SpacingMs, tg.TimeoutMs = 10, 200, 2000
	a := adviseTarget(tg, passStats{}, 1)
	if len(a.Suggestions) == 0 || a.Suggestions[0].Patch["interval_s"] != int64(27) {
		t.Fatalf("expected a 27s interval for a legacy target, got %+v", a)
	}
}
