package main

import (
	"encoding/json"
	"sync"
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

// stepVentPulsesByHand stops c starting real pulse train goroutines, so
// a test can step the train itself with ventPulseStep.
func stepVentPulsesByHand(c *Controller) {
	c.runVentPulseTrain = func(uint64) {}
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
	cfg.Vent = VentConfig{Duration: 3 * time.Second, OnTime: 15 * time.Millisecond, OffTime: 300 * time.Millisecond}
	live := NewLiveConfig(cfg)
	io := NewSimulatedIO()
	defer io.Close()
	c := NewController(live, io)
	stepVentPulsesByHand(c)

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
	gen := c.ventPulseGen
	for i, want := range []struct {
		open bool
		hold time.Duration
	}{
		{true, 15 * time.Millisecond},
		{false, 300 * time.Millisecond},
		{true, 15 * time.Millisecond},
		{false, 300 * time.Millisecond},
	} {
		hold, ok := c.ventPulseStep(gen)
		if !ok {
			t.Fatalf("pulse train ended at step %d", i)
		}
		if got := relayOn(t, io, VentValve); got != want.open || hold != want.hold {
			t.Errorf("step %d: vent = %v for %v, want %v for %v", i, got, hold, want.open, want.hold)
		}
	}
	c.tickVent(start.Add(3*time.Second - time.Millisecond))
	if got := c.Status().Phase; got != PhaseVenting {
		t.Fatalf("phase = %v, want still venting just before the duration", got)
	}
	c.tickVent(start.Add(3 * time.Second))
	if _, ok := c.ventPulseStep(gen); ok {
		t.Error("pulse train should end with the vent duration")
	}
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
	stepVentPulsesByHand(c)
	completeFill(t, c, io, Nozzle700)
	gen := c.ventPulseGen
	c.ventPulseStep(gen)
	if !relayOn(t, io, VentValve) {
		t.Fatal("vent should be open at the start of its first pulse")
	}
	c.Stop()
	c.ventPulseStep(gen) // would close
	c.ventPulseStep(gen) // would re-open
	c.tickVent(c.ventStartedAt)
	if relayOn(t, io, VentValve) {
		t.Error("vent re-opened after Stop")
	}
}

func TestVentDTOValidation(t *testing.T) {
	base := DefaultConfig()
	for _, tc := range []struct {
		on, off int
		ok      bool
	}{
		{15, 300, true},
		{1, 0, true},
		{0, 300, false},
		{-1, 300, false},
		{15, -1, false},
	} {
		dto := ToDTO(base)
		dto.Vent.OnTimeMs = &tc.on
		dto.Vent.OffTimeMs = &tc.off
		got, err := FromDTO(base, dto)
		if (err == nil) != tc.ok {
			t.Errorf("on %d off %d: err = %v, want ok=%v", tc.on, tc.off, err, tc.ok)
		}
		if err == nil && (got.Vent.OnTime != time.Duration(tc.on)*time.Millisecond || got.Vent.OffTime != time.Duration(tc.off)*time.Millisecond) {
			t.Errorf("on %d off %d: got %+v", tc.on, tc.off, got.Vent)
		}
	}
}

func TestDefaultVentPulseTimes(t *testing.T) {
	v := DefaultConfig().Vent
	if v.OnTime != 15*time.Millisecond || v.OffTime != 300*time.Millisecond {
		t.Errorf("default vent pulse = %v on / %v off, want 15ms / 300ms", v.OnTime, v.OffTime)
	}
	dto := ventToDTO(v)
	if *dto.OnTimeMs != 15 || *dto.OffTimeMs != 300 {
		t.Errorf("DTO = %d/%d ms, want 15/300", *dto.OnTimeMs, *dto.OffTimeMs)
	}
}

// ventEdgeIO records when VentValve changes state.
type ventEdgeIO struct {
	IO
	mu    sync.Mutex
	edges []ventEdge
}

type ventEdge struct {
	at   time.Time
	open bool
}

func (v *ventEdgeIO) SetRelay(r RelayOutput, on bool) error {
	if r == VentValve {
		v.mu.Lock()
		if n := len(v.edges); n == 0 || v.edges[n-1].open != on {
			v.edges = append(v.edges, ventEdge{time.Now(), on})
		}
		v.mu.Unlock()
	}
	return v.IO.SetRelay(r, on)
}

// The real pulse train holds the vent open for the on time even though
// it's far shorter than the control loop's poll period.
func TestVentPulseTrainRealTiming(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Vent = VentConfig{Duration: time.Hour, OnTime: 15 * time.Millisecond, OffTime: 40 * time.Millisecond}
	sim := NewSimulatedIO()
	defer sim.Close()
	io := &ventEdgeIO{IO: sim}
	c := NewController(NewLiveConfig(cfg), io)
	c.mu.Lock()
	c.phase = PhaseVenting
	c.startVentPulsesLocked()
	c.mu.Unlock()
	time.Sleep(250 * time.Millisecond)
	c.Stop()
	time.Sleep(60 * time.Millisecond)

	io.mu.Lock()
	edges := append([]ventEdge(nil), io.edges...)
	io.mu.Unlock()
	if len(edges) < 6 {
		t.Fatalf("only %d vent edges in 250ms, want several 15/40ms pulses", len(edges))
	}
	if !edges[0].open || edges[len(edges)-1].open {
		t.Errorf("train should start open and finish closed after Stop: %+v", edges)
	}
	// Generous tolerance for a loaded test machine; on time well under
	// the 100ms poll period is the point.
	for i := 0; i+1 < len(edges)-1; i++ {
		d := edges[i+1].at.Sub(edges[i].at)
		want := 40 * time.Millisecond
		if edges[i].open {
			want = 15 * time.Millisecond
		}
		if d < want || d > want+10*time.Millisecond {
			t.Errorf("edge %d (open=%v) held %v, want ~%v", i, edges[i].open, d, want)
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
	if got.Vent.Duration != 4*time.Second || got.Vent.OnTime != base.Vent.OnTime || got.Vent.OffTime != base.Vent.OffTime {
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
