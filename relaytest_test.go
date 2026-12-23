package main

import (
	"testing"
	"time"
)

// newRelayTestController builds a controller over a CompositeIO whose
// relay module isn't live, so assigned ports go to the simulator and
// spare ports to CompositeIO's simulated ports - the same path the
// relay test page takes with no hardware attached.
func newRelayTestController(t *testing.T) (*Controller, *CompositeIO) {
	t.Helper()
	live := NewLiveConfig(DefaultConfig())
	sim := NewSimulatedIO()
	t.Cleanup(func() { sim.Close() })
	rm := NewRelayModule(live, nil)
	cio := NewCompositeIO(sim, NewPressureModule(live, nil), NewTemperatureModule(live, nil), rm,
		NewDigitalInputModule(live, nil), NewLedModule(live, nil), NewFlowModule(live, nil))
	return NewController(live, cio), cio
}

func portOf(t *testing.T, c *Controller, r RelayOutput) int {
	t.Helper()
	port, ok := relayPort(c.live.Snapshot().RelayModule, r)
	if !ok {
		t.Fatalf("%s has no port in the default config", r)
	}
	return port
}

func TestRelayTestRequiresManualMode(t *testing.T) {
	c, _ := newRelayTestController(t)
	if err := c.RelayTestSet(portOf(t, c, VentValve), true); err == nil {
		t.Fatal("expected a press to be refused outside manual mode")
	}
	if on, _ := c.io.RelayState(VentValve); on {
		t.Error("VentValve closed despite the refusal")
	}
}

func TestRelayTestPressAndRelease(t *testing.T) {
	c, cio := newRelayTestController(t)
	if err := c.SetManualMode(true); err != nil {
		t.Fatal(err)
	}
	vent := portOf(t, c, VentValve)
	const spare = 14 // unassigned in the default config

	for _, port := range []int{vent, spare} {
		if err := c.RelayTestSet(port, true); err != nil {
			t.Fatalf("press port %d: %v", port, err)
		}
	}
	if on, _ := c.io.RelayState(VentValve); !on {
		t.Error("VentValve should be closed while its port is held")
	}
	if on, _ := cio.RelayPortState(spare); !on {
		t.Error("spare port should be closed while held")
	}

	st := c.RelayTestStatus()
	if len(st.Ports) != RelayPortCount {
		t.Fatalf("status has %d ports, want %d", len(st.Ports), RelayPortCount)
	}
	if p := st.Ports[vent]; !p.On || !p.Held || p.Assigned != VentValve.String() {
		t.Errorf("status port %d = %+v, want on, held, assigned VentValve", vent, p)
	}
	if p := st.Ports[spare]; !p.On || !p.Held || p.Assigned != "" {
		t.Errorf("status port %d = %+v, want on, held, unassigned", spare, p)
	}

	for _, port := range []int{vent, spare} {
		if err := c.RelayTestSet(port, false); err != nil {
			t.Fatalf("release port %d: %v", port, err)
		}
	}
	if on, _ := c.io.RelayState(VentValve); on {
		t.Error("VentValve should open on release")
	}
	if on, _ := cio.RelayPortState(spare); on {
		t.Error("spare port should open on release")
	}
}

func TestRelayTestDeadManTimeout(t *testing.T) {
	c, _ := newRelayTestController(t)
	if err := c.SetManualMode(true); err != nil {
		t.Fatal(err)
	}
	port := portOf(t, c, H2Input)
	t0 := time.Now()

	if err := c.relayTestSetAt(port, true, t0); err != nil {
		t.Fatal(err)
	}
	// A repeated press extends the hold past the first deadline.
	if err := c.relayTestSetAt(port, true, t0.Add(800*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	c.tickRelayTest(t0.Add(1500 * time.Millisecond))
	if on, _ := c.io.RelayState(H2Input); !on {
		t.Fatal("relay opened although the press was repeated in time")
	}
	// No repeat after that: the dead-man opens it.
	c.tickRelayTest(t0.Add(1800*time.Millisecond + relayTestHoldTimeout))
	if on, _ := c.io.RelayState(H2Input); on {
		t.Error("relay should open once presses stop arriving")
	}
}

func TestRelayTestRepeatDoesNotReclose(t *testing.T) {
	c, _ := newRelayTestController(t)
	if err := c.SetManualMode(true); err != nil {
		t.Fatal(err)
	}
	port := portOf(t, c, H2Input)
	if err := c.RelayTestSet(port, true); err != nil {
		t.Fatal(err)
	}
	// Something else (e.g. an emergency stop) opens it meanwhile.
	_ = c.io.SetRelay(H2Input, false)
	if err := c.RelayTestSet(port, true); err != nil {
		t.Fatal(err)
	}
	if on, _ := c.io.RelayState(H2Input); on {
		t.Error("a repeated press must not re-close a relay something else opened")
	}
}

func TestRelayTestReleaseIgnoresUnheldPort(t *testing.T) {
	c, _ := newRelayTestController(t)
	_ = c.io.SetRelay(H2Input, true) // driven by the controller, not the test page
	if err := c.RelayTestSet(portOf(t, c, H2Input), false); err != nil {
		t.Fatal(err)
	}
	if on, _ := c.io.RelayState(H2Input); !on {
		t.Error("a release must not open a relay the test page isn't holding")
	}
}

func TestRelayTestLeavingManualModeReleasesHeld(t *testing.T) {
	c, cio := newRelayTestController(t)
	if err := c.SetManualMode(true); err != nil {
		t.Fatal(err)
	}
	const spare = 15
	for _, port := range []int{portOf(t, c, H2Input), spare} {
		if err := c.RelayTestSet(port, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.SetManualMode(false); err != nil {
		t.Fatal(err)
	}
	if on, _ := c.io.RelayState(H2Input); on {
		t.Error("H2Input should open when manual mode is turned off")
	}
	if on, _ := cio.RelayPortState(spare); on {
		t.Error("spare port should open when manual mode is turned off")
	}
	// The pumps are off, so the relief solenoid stays de-energised.
	if on, _ := c.io.RelayState(Valve1B); on {
		t.Error("Valve1B should be de-energised with the pumps off")
	}
}

func TestRelayTestFansNotOverridden(t *testing.T) {
	c, _ := newRelayTestController(t)
	if err := c.SetManualMode(true); err != nil {
		t.Fatal(err)
	}
	if err := c.RelayTestSet(portOf(t, c, CoolingFan), true); err != nil {
		t.Fatal(err)
	}
	c.tickFans(time.Now()) // pumps off, oil cool: would switch CoolingFan off
	if on, _ := c.io.RelayState(CoolingFan); !on {
		t.Error("tickFans must leave a held CoolingFan closed")
	}
}

func TestRelayTestPumpRefusedWhileFaulted(t *testing.T) {
	c, _ := newRelayTestController(t)
	if err := c.SetManualMode(true); err != nil {
		t.Fatal(err)
	}
	c.raiseFault("test fault")
	if err := c.RelayTestSet(portOf(t, c, Pump1), true); err == nil {
		t.Error("expected closing a pump relay to be refused while faulted")
	}
	if on, _ := c.io.RelayState(Pump1); on {
		t.Error("Pump1 closed despite the fault")
	}
}

func TestRelayTestPortOutOfRange(t *testing.T) {
	c, _ := newRelayTestController(t)
	if err := c.SetManualMode(true); err != nil {
		t.Fatal(err)
	}
	for _, port := range []int{-1, RelayPortCount} {
		if err := c.RelayTestSet(port, true); err == nil {
			t.Errorf("port %d should be refused", port)
		}
	}
}

func TestRelayTestReliefNeedsPump(t *testing.T) {
	c, _ := newRelayTestController(t)
	if err := c.SetManualMode(true); err != nil {
		t.Fatal(err)
	}
	relief := portOf(t, c, Valve1B)
	if err := c.RelayTestSet(relief, true); err == nil {
		t.Error("pressing a relief valve with its pump off should be refused")
	}
	if err := c.ManualSetPump(1, true); err != nil {
		t.Fatal(err)
	}
	if err := c.RelayTestSet(relief, true); err != nil {
		t.Fatal(err)
	}
	if on, _ := c.io.RelayState(Valve1B); !on {
		t.Error("Valve1B should energise while Pump1 runs")
	}
}
