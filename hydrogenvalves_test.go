package main

import (
	"encoding/json"
	"testing"
	"time"
)

func relayOn(t *testing.T, io IO, r RelayOutput) bool {
	t.Helper()
	on, err := io.RelayState(r)
	if err != nil {
		t.Fatal(err)
	}
	return on
}

func TestStartOpensInputAndSelectedOutput(t *testing.T) {
	for _, tc := range []struct {
		nozzle   NozzleSize
		open     RelayOutput
		shut     RelayOutput
		pressure float64
	}{
		{Nozzle350, H2Output350, H2Output700, 300},
		{Nozzle700, H2Output700, H2Output350, 600},
	} {
		live := NewLiveConfig(DefaultConfig())
		io := NewSimulatedIO()
		c := NewController(live, io)
		if err := c.Start(JobRequest{TargetPressureBar: tc.pressure, TargetMassKg: 999, Nozzle: tc.nozzle}); err != nil {
			t.Fatal(err)
		}
		if !relayOn(t, io, H2Input) || !relayOn(t, io, tc.open) || relayOn(t, io, tc.shut) {
			t.Errorf("%d bar: H2Input=%v %v=%v %v=%v, want input and %v open only", tc.nozzle,
				relayOn(t, io, H2Input), tc.open, relayOn(t, io, tc.open), tc.shut, relayOn(t, io, tc.shut), tc.open)
		}
		c.Stop()
		for _, r := range []RelayOutput{H2Input, H2Output350, H2Output700} {
			if relayOn(t, io, r) {
				t.Errorf("%d bar: %v still open after Stop", tc.nozzle, r)
			}
		}
		io.Close()
	}
}

func TestStartRequiresOutputSelectionWhen700BarFitted(t *testing.T) {
	live := NewLiveConfig(DefaultConfig()) // Has700Bar: true
	io := NewSimulatedIO()
	defer io.Close()
	c := NewController(live, io)
	if err := c.Start(JobRequest{TargetPressureBar: 300, TargetMassKg: 999}); err == nil {
		t.Fatal("expected Start without a selected output to be refused on a 700 bar system")
	}
}

func TestStartAssumes350On350OnlySystem(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Nozzles.Has700Bar = false
	live := NewLiveConfig(cfg)
	io := NewSimulatedIO()
	defer io.Close()
	c := NewController(live, io)
	if err := c.Start(JobRequest{TargetPressureBar: 300, TargetMassKg: 999}); err != nil {
		t.Fatal(err)
	}
	if !relayOn(t, io, H2Output350) || relayOn(t, io, H2Output700) {
		t.Error("expected the 350 bar output to be opened by default")
	}
}

func TestFaultClosesHydrogenValves(t *testing.T) {
	live := NewLiveConfig(DefaultConfig())
	io := NewSimulatedIO()
	defer io.Close()
	c := NewController(live, io)
	if err := c.Start(JobRequest{TargetPressureBar: 300, TargetMassKg: 999, Nozzle: Nozzle350}); err != nil {
		t.Fatal(err)
	}
	c.raiseFault("test fault")
	for _, r := range []RelayOutput{H2Input, H2Output350, H2Output700} {
		if relayOn(t, io, r) {
			t.Errorf("%v still open after a fault", r)
		}
	}
}

// completeFill starts a low-target fill and drives it to target reached.
func completeFill(t *testing.T, c *Controller, io *SimulatedIO, nozzle NozzleSize) {
	t.Helper()
	if err := c.Start(JobRequest{TargetPressureBar: 6, TargetMassKg: 999, Nozzle: nozzle}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 60; i++ {
		io.step()
	}
	c.superviseJob()
}

func TestCompletionClosesValvesAndPulsesVent(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Vent = VentConfig{Duration: 3 * time.Second, PulsePeriod: time.Second, DutyCyclePercent: 25}
	live := NewLiveConfig(cfg)
	io := NewSimulatedIO()
	defer io.Close()
	c := NewController(live, io)

	// A 350 bar fill still vents on a system with the 700 bar option.
	completeFill(t, c, io, Nozzle350)
	if got := c.Status().Phase; got != PhaseVenting {
		t.Fatalf("phase = %v, want venting", got)
	}
	for _, r := range []RelayOutput{H2Input, H2Output350, H2Output700} {
		if relayOn(t, io, r) {
			t.Errorf("%v still open after completion", r)
		}
	}

	start := c.ventStartedAt
	for _, step := range []struct {
		at   time.Duration
		open bool
	}{
		{0, true},
		{200 * time.Millisecond, true},
		{300 * time.Millisecond, false},
		{900 * time.Millisecond, false},
		{1100 * time.Millisecond, true},
		{1500 * time.Millisecond, false},
		{2050 * time.Millisecond, true},
	} {
		c.tickVent(start.Add(step.at))
		if got := relayOn(t, io, VentValve); got != step.open {
			t.Errorf("vent at %v = %v, want %v", step.at, got, step.open)
		}
		if got := c.Status().Phase; got != PhaseVenting {
			t.Fatalf("phase at %v = %v, want venting", step.at, got)
		}
	}
	c.tickVent(start.Add(3 * time.Second))
	if relayOn(t, io, VentValve) {
		t.Error("vent should be closed once the duration has elapsed")
	}
	if got := c.Status().Phase; got != PhaseComplete {
		t.Errorf("phase = %v, want complete", got)
	}
}

func TestNoVentOn350OnlySystem(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Nozzles.Has700Bar = false
	live := NewLiveConfig(cfg)
	io := NewSimulatedIO()
	defer io.Close()
	c := NewController(live, io)
	completeFill(t, c, io, Nozzle350)
	if got := c.Status().Phase; got != PhaseComplete {
		t.Fatalf("phase = %v, want complete", got)
	}
	if relayOn(t, io, VentValve) {
		t.Error("vent should not open on a 350 bar only system")
	}
}

func TestStopDuringVentLeavesVentClosed(t *testing.T) {
	live := NewLiveConfig(DefaultConfig())
	io := NewSimulatedIO()
	defer io.Close()
	c := NewController(live, io)
	completeFill(t, c, io, Nozzle700)
	c.tickVent(c.ventStartedAt)
	if !relayOn(t, io, VentValve) {
		t.Fatal("vent should be open at the start of its first pulse")
	}
	c.Stop()
	c.tickVent(c.ventStartedAt)
	if relayOn(t, io, VentValve) {
		t.Error("vent re-opened after Stop")
	}
}

func TestVentDTOValidation(t *testing.T) {
	base := DefaultConfig()
	for _, tc := range []struct {
		period int
		duty   float64
		ok     bool
	}{
		{1000, 50, true},
		{1000, 100, true},
		{0, 50, false},
		{1000, 0, false},
		{1000, 101, false},
	} {
		dto := ToDTO(base)
		dto.Vent.PulsePeriodMs = &tc.period
		dto.Vent.DutyCyclePercent = &tc.duty
		_, err := FromDTO(base, dto)
		if (err == nil) != tc.ok {
			t.Errorf("period %d duty %v: err = %v, want ok=%v", tc.period, tc.duty, err, tc.ok)
		}
	}
}

// A config file saved before the hydrogen valves and vent pulsing
// existed must still load, picking up the new defaults.
func TestLegacyConfigGainsHydrogenRelaysAndVentPulse(t *testing.T) {
	base := DefaultConfig()
	dto := ToDTO(base)
	dto.RelayModule.Channels = dto.RelayModule.Channels[:9]
	dto.Vent = VentConfigDTO{DurationMs: 4000}
	raw, err := json.Marshal(dto)
	if err != nil {
		t.Fatal(err)
	}
	var reloaded ConfigDTO
	if err := json.Unmarshal(raw, &reloaded); err != nil {
		t.Fatal(err)
	}
	got, err := FromDTO(base, reloaded)
	if err != nil {
		t.Fatalf("legacy config rejected: %v", err)
	}
	want := map[int]RelayOutput{9: H2Input, 10: H2Output700, 11: H2Output350}
	for i, r := range want {
		ch := got.RelayModule.Channels[i]
		if !ch.Enabled || ch.Assigned != r {
			t.Errorf("channel %d = %+v, want enabled %v", i, ch, r)
		}
	}
	if got.Vent.Duration != 4*time.Second || got.Vent.PulsePeriod != base.Vent.PulsePeriod || got.Vent.DutyCyclePercent != base.Vent.DutyCyclePercent {
		t.Errorf("vent = %+v, want 4s with default pulse settings", got.Vent)
	}
}

// A legacy channel already using a new relay's default port keeps it;
// the new relay is left unassigned rather than clashing.
func TestLegacyConfigPaddingAvoidsPortClash(t *testing.T) {
	base := DefaultConfig()
	dto := ToDTO(base)
	dto.RelayModule.Channels = dto.RelayModule.Channels[:9]
	dto.RelayModule.Channels[8].Port = 9 // CoolingFan moved onto H2Input's default port
	got, err := FromDTO(base, dto)
	if err != nil {
		t.Fatalf("legacy config rejected: %v", err)
	}
	if got.RelayModule.Channels[9].Enabled {
		t.Errorf("channel 9 = %+v, want disabled (port 9 already used)", got.RelayModule.Channels[9])
	}
}
