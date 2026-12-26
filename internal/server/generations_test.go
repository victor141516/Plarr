package server

import "testing"

func TestGenerationsRejectRequestsOfReplacedSources(t *testing.T) {
	var g generations
	accepted := func(err error) bool { return err == nil }
	for _, step := range []struct {
		name string
		got  bool
		want bool
	}{
		{"child before its master", accepted(g.check("player", 1)), false},
		{"master", accepted(g.open("player", 2)), true},
		{"child of an older source", accepted(g.check("player", 1)), false},
		{"child of the current source", accepted(g.check("player", 2)), true},
		{"late master of an older source", accepted(g.open("player", 1)), false},
		{"same master again", accepted(g.open("player", 2)), true},
		{"newer master", accepted(g.open("player", 3)), true},
		{"another player", accepted(g.check("other", 3)), false},
		{"client without generations", accepted(g.check("player", 0)), true},
	} {
		if step.got != step.want {
			t.Errorf("%s: accepted=%v, want %v", step.name, step.got, step.want)
		}
	}
}

func TestReloadingAMasterDoesNotStopItsEncoders(t *testing.T) {
	var g generations
	stops := 0
	open := func(generation uint64) {
		t.Helper()
		if err := g.open("player", generation); err != nil {
			t.Fatal(err)
		}
		if err := g.switchSource("player", generation, func(string) { stops++ }); err != nil {
			t.Fatal(err)
		}
	}
	open(4)
	open(4)
	if stops != 1 {
		t.Fatalf("opening one source twice stopped encoders %d times, want once", stops)
	}
	open(5)
	if stops != 2 {
		t.Fatal("a new source left the previous encoders running")
	}
	if err := g.switchSource("player", 4, func(string) { stops++ }); err == nil || stops != 2 {
		t.Fatal("a slow request of an old source stopped the current one")
	}
}
