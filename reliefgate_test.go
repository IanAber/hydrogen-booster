package main

import "testing"

func TestReliefGateOnlyEnergisesWithPump(t *testing.T) {
	live := NewLiveConfig(DefaultConfig())
	sim := NewSimulatedIO()
	defer sim.Close()
	g := newReliefGateIO(live, sim)

	state := func(r RelayOutput) bool { on, _ := sim.RelayState(r); return on }

	_ = g.SetRelay(Valve1B, true)
	if state(Valve1B) {
		t.Fatal("Valve1B must stay de-energised while Pump1 is off")
	}
	_ = g.SetRelay(Pump2, true)
	if state(Valve1B) {
		t.Fatal("Pump2 must not release stage 1's relief")
	}
	_ = g.SetRelay(Pump1, true)
	if !state(Valve1B) {
		t.Fatal("starting Pump1 should apply the requested Valve1B state")
	}
	_ = g.SetRelay(Valve1B, false)
	if state(Valve1B) {
		t.Fatal("Valve1B should follow requests while Pump1 runs")
	}
	_ = g.SetRelay(Valve1B, true)
	_ = g.SetRelay(Pump1, false)
	if state(Pump1) || state(Valve1B) {
		t.Fatal("stopping Pump1 should de-energise Valve1B")
	}
	_ = g.SetRelay(Valve2B, true)
	if !state(Valve2B) {
		t.Fatal("Valve2B should energise while Pump2 runs")
	}
	_ = g.SetRelay(VentValve, true)
	if !state(VentValve) {
		t.Fatal("other relays pass straight through")
	}
}

// TestJobReliefFollowsPumps runs the real start/stop path: relief
// valves energise for homing once the pumps start, and drop when the
// job stops them.
func TestJobReliefFollowsPumps(t *testing.T) {
	live := NewLiveConfig(DefaultConfig())
	sim := NewSimulatedIO()
	defer sim.Close()
	c := NewController(live, sim)
	if err := c.SetManualMode(true); err != nil {
		t.Fatal(err)
	}
	startPumps(t, c)
	for _, r := range []RelayOutput{Valve1B, Valve2B} {
		if on, _ := sim.RelayState(r); !on {
			t.Errorf("%v should be energised (open) with its pump running", r)
		}
	}
	if err := c.SetManualMode(false); err != nil {
		t.Fatal(err)
	}
	for _, r := range []RelayOutput{Pump1, Pump2, Valve1B, Valve2B} {
		if on, _ := sim.RelayState(r); on {
			t.Errorf("%v should be off once manual mode stops the pumps", r)
		}
	}
}
