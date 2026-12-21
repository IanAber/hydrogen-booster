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

func TestVentStepsDownOnOutputPressure(t *testing.T) {
	r := newFinalVentRig(t)
	c := r.c
	r.setPressure(0)
	// A 350 bar fill still vents on a system with the 700 bar option.
	if err := c.Start(JobRequest{TargetPressureBar: 300, TargetMassKg: 999, Nozzle: Nozzle350}); err != nil {
		t.Fatal(err)
	}
	r.setPressure(320)
	c.superviseJob()
	r.expect("target reached", PhaseVenting, false, false, false, false)

	pulses := func(stage string, on, off time.Duration) {
		t.Helper()
		gen := c.ventPulseGen
		for i, want := range []struct {
			open bool
			hold time.Duration
		}{{true, on}, {false, off}, {true, on}} {
			hold, ok := c.ventPulseStep(gen)
			if !ok {
				t.Fatalf("%s: pulse train ended at step %d", stage, i)
			}
			if got := relayOn(t, r.io, VentValve); got != want.open || hold != want.hold {
				t.Errorf("%s step %d: vent = %v for %v, want %v for %v", stage, i, got, hold, want.open, want.hold)
			}
		}
		c.ventPulseStep(gen) // leave it closed
	}
	tick := func(bar float64) {
		r.setPressure(bar)
		c.tickVent(time.Now())
	}

	pulses("fast", 35*time.Millisecond, 300*time.Millisecond)
	tick(201)
	pulses("above intermediate", 35*time.Millisecond, 300*time.Millisecond)
	tick(200)
	pulses("intermediate", 60*time.Millisecond, 150*time.Millisecond)
	tick(210) // a bounce back over doesn't undo the step
	pulses("bounce", 60*time.Millisecond, 150*time.Millisecond)

	tick(100)
	r.expect("third stage - held open", PhaseVenting, true, false, false, false)
	if _, ok := c.ventPulseStep(c.ventPulseGen); ok {
		t.Error("pulsing should stop once the vent is held open")
	}
	tick(120)
	r.expect("bounce while held open", PhaseVenting, true, false, false, false)
	tick(0.5)
	r.expect("above final pressure", PhaseVenting, true, false, false, false)

	tick(0)
	r.expect("final pressure", PhaseComplete, false, false, false, false)
	if !c.finalVentArmed {
		t.Error("final vent should be armed once the vent completes")
	}
}

// A vent whose pressure never reaches the final pressure still ends at
// its maximum time, so new fills aren't refused indefinitely.
func TestVentEndsAtMaximumTime(t *testing.T) {
	r := newFinalVentRig(t)
	c := r.c
	r.setPressure(0)
	if err := c.Start(JobRequest{TargetPressureBar: 300, TargetMassKg: 999, Nozzle: Nozzle700}); err != nil {
		t.Fatal(err)
	}
	r.setPressure(320)
	c.superviseJob()
	r.setPressure(0.4) // held open, but a sensor offset keeps it above 0
	start := c.ventStartedAt
	maxTime := c.live.Snapshot().Vent.MaxTime
	c.tickVent(start.Add(maxTime - time.Millisecond))
	r.expect("just before the maximum time", PhaseVenting, true, false, false, false)
	c.tickVent(start.Add(maxTime))
	r.expect("maximum time", PhaseComplete, false, false, false, false)
	if !c.finalVentArmed {
		t.Error("final vent should be armed after the vent times out")
	}
	if err := c.Start(JobRequest{TargetPressureBar: 300, TargetMassKg: 999, Nozzle: Nozzle700}); err != nil {
		t.Errorf("a new fill should be allowed after the vent times out: %v", err)
	}
}

// A fill that ends at a pressure already in a later stage skips straight to it.
func TestVentStartsInLaterStageAtLowPressure(t *testing.T) {
	r := newFinalVentRig(t)
	r.setPressure(0)
	if err := r.c.Start(JobRequest{TargetPressureBar: 80, TargetMassKg: 999, Nozzle: Nozzle700}); err != nil {
		t.Fatal(err)
	}
	r.setPressure(80)
	r.c.superviseJob()
	r.c.tickVent(time.Now())
	r.expect("held open from the start", PhaseVenting, true, false, false, false)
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
	ip := func(n int) *int { return &n }
	fp := func(f float64) *float64 { return &f }
	for _, tc := range []struct {
		name string
		dto  VentConfigDTO
		ok   bool
	}{
		{"defaults", VentConfigDTO{}, true},
		{"custom", VentConfigDTO{OnTimeMs: ip(25), OffTimeMs: ip(0), SlowPressureBar: fp(250), SlowOnTimeMs: ip(45), SlowOffTimeMs: ip(25), OpenPressureBar: fp(50), EndPressureBar: fp(2)}, true},
		{"zero on time", VentConfigDTO{OnTimeMs: ip(0)}, false},
		{"on time below solenoid minimum", VentConfigDTO{OnTimeMs: ip(20)}, false},
		{"on time not a 5 ms step", VentConfigDTO{OnTimeMs: ip(37)}, false},
		{"negative off time", VentConfigDTO{OffTimeMs: ip(-5)}, false},
		{"off time below solenoid minimum", VentConfigDTO{OffTimeMs: ip(10)}, false},
		{"off time not a 5 ms step", VentConfigDTO{OffTimeMs: ip(302)}, false},
		{"zero slow on time", VentConfigDTO{SlowOnTimeMs: ip(0)}, false},
		{"slow on time below solenoid minimum", VentConfigDTO{SlowOnTimeMs: ip(15)}, false},
		{"slow on time not a 5 ms step", VentConfigDTO{SlowOnTimeMs: ip(61)}, false},
		{"negative slow off time", VentConfigDTO{SlowOffTimeMs: ip(-1)}, false},
		{"slow off time below solenoid minimum", VentConfigDTO{SlowOffTimeMs: ip(20)}, false},
		{"negative final pressure", VentConfigDTO{EndPressureBar: fp(-1)}, false},
		{"third stage at final", VentConfigDTO{OpenPressureBar: fp(0)}, false},
		{"intermediate at third stage", VentConfigDTO{SlowPressureBar: fp(100)}, false},
		{"zero max time", VentConfigDTO{MaxTimeSec: ip(0)}, false},
		{"custom max time", VentConfigDTO{MaxTimeSec: ip(30)}, true},
	} {
		dto := ToDTO(base)
		dto.Vent = tc.dto
		if _, err := FromDTO(base, dto); (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want ok=%v", tc.name, err, tc.ok)
		}
	}
}

func TestDefaultVentPulseTimes(t *testing.T) {
	v := DefaultConfig().Vent
	want := VentConfig{
		OnTime: 35 * time.Millisecond, OffTime: 300 * time.Millisecond,
		SlowPressureBar: 200, SlowOnTime: 60 * time.Millisecond, SlowOffTime: 150 * time.Millisecond,
		OpenPressureBar: 100, EndPressureBar: 0,
		MaxTime: 2 * time.Minute,
	}
	if v != want {
		t.Errorf("default vent = %+v, want %+v", v, want)
	}
	if got, err := ventFromDTO(VentConfig{}, ventToDTO(v)); err != nil || got != v {
		t.Errorf("DTO round trip = %+v, %v", got, err)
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
	cfg.Vent.OnTime, cfg.Vent.OffTime = 35*time.Millisecond, 40*time.Millisecond
	sim := NewSimulatedIO()
	defer sim.Close()
	io := &ventEdgeIO{IO: sim}
	c := NewController(NewLiveConfig(cfg), io)
	c.mu.Lock()
	c.phase = PhaseVenting
	c.startVentPulsesLocked()
	c.mu.Unlock()
	time.Sleep(300 * time.Millisecond)
	c.Stop()
	time.Sleep(60 * time.Millisecond)

	io.mu.Lock()
	edges := append([]ventEdge(nil), io.edges...)
	io.mu.Unlock()
	if len(edges) < 6 {
		t.Fatalf("only %d vent edges in 300ms, want several 35/40ms pulses", len(edges))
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
			want = 35 * time.Millisecond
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
	dto.Vent = VentConfigDTO{}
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
	if got.Vent != base.Vent {
		t.Errorf("vent = %+v, want the defaults", got.Vent)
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
