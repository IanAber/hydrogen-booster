package main

import (
	"testing"
	"time"
)

// finalVentRig is a controller whose simulated output pressure only
// changes when the test sets it (the simulator's own physics goroutine
// is stopped), so each pressure step of the final vent can be driven
// exactly.
type finalVentRig struct {
	t  *testing.T
	c  *Controller
	io *SimulatedIO
}

func newFinalVentRig(t *testing.T) *finalVentRig {
	cfg := DefaultConfig()
	cfg.FinalVent = FinalVentConfig{IdlePeriod: time.Minute, RepressuriseTime: 2 * time.Second, MainVentPressureBar: 50, IdlePressureBar: 5}
	io := NewSimulatedIO()
	io.Close() // stop the background physics - pressure is set by hand below
	c := NewController(NewLiveConfig(cfg), io)
	stepVentPulsesByHand(c)
	return &finalVentRig{t: t, c: c, io: io}
}

// pulse steps the current vent pulse train, reporting whether it's
// still running.
func (r *finalVentRig) pulse() bool {
	_, ok := r.c.ventPulseStep(r.c.ventPulseGen)
	return ok
}

func (r *finalVentRig) setPressure(bar float64) {
	r.io.mu.Lock()
	r.io.outP = bar
	r.io.mu.Unlock()
	r.c.tickOutputPressureFilter()
}

// completeFill runs a fill to target and through its post-fill pulsed
// vent, returning when the idle period started.
func (r *finalVentRig) completeFill() time.Time {
	r.t.Helper()
	r.setPressure(0)
	if err := r.c.Start(JobRequest{TargetPressureBar: 600, TargetMassKg: 999, Nozzle: Nozzle700}); err != nil {
		r.t.Fatal(err)
	}
	r.setPressure(650)
	r.c.superviseJob()
	if got := r.c.Status().Phase; got != PhaseVenting {
		r.t.Fatalf("phase = %v, want venting", got)
	}
	r.setPressure(0)
	r.c.tickVent(time.Now())
	if got := r.c.Status().Phase; got != PhaseComplete {
		r.t.Fatalf("phase = %v, want complete after the pulsed vent", got)
	}
	if !r.c.finalVentArmed {
		r.t.Fatal("final vent should be armed after the post-fill vent")
	}
	return r.c.lastActivity
}

func (r *finalVentRig) expect(stage string, phase Phase, vent, in, o700, o350 bool) {
	r.t.Helper()
	if got := r.c.Status().Phase; got != phase {
		r.t.Errorf("%s: phase = %v, want %v", stage, got, phase)
	}
	for _, x := range []struct {
		r    RelayOutput
		want bool
	}{{VentValve, vent}, {H2Input, in}, {H2Output700, o700}, {H2Output350, o350}} {
		if got := relayOn(r.t, r.io, x.r); got != x.want {
			r.t.Errorf("%s: %v = %v, want %v", stage, x.r, got, x.want)
		}
	}
}

func TestFinalVentSequence(t *testing.T) {
	r := newFinalVentRig(t)
	idleFrom := r.completeFill()
	c := r.c

	c.tickFinalVent(idleFrom.Add(time.Minute - time.Millisecond))
	r.expect("idle period", PhaseComplete, false, false, false, false)

	// The post-fill vent left the line at 0 bar; the final vent runs anyway.
	start := idleFrom.Add(time.Minute)
	c.tickFinalVent(start)
	r.expect("final vent start - repressurising", PhaseDepressurising, false, false, true, false)
	if !c.Status().Running {
		t.Error("Status.Running should be true during the final vent")
	}
	// Still near 0 bar while the line refills: no pressure step fires.
	r.setPressure(1)
	c.tickFinalVent(start.Add(1900 * time.Millisecond))
	if r.pulse() {
		t.Error("the vent shouldn't pulse while the line repressurises")
	}
	r.expect("repressurising at 1 bar", PhaseDepressurising, false, false, true, false)

	r.setPressure(650)
	c.tickFinalVent(start.Add(2 * time.Second))
	r.expect("repressurised", PhaseDepressurising, false, false, true, false)
	r.pulse()
	r.expect("pulse open", PhaseDepressurising, true, false, true, false)
	r.pulse()
	r.expect("pulse closed", PhaseDepressurising, false, false, true, false)

	r.setPressure(351)
	c.tickFinalVent(start.Add(1100 * time.Millisecond))
	r.pulse()
	r.expect("above 350", PhaseDepressurising, true, false, true, false)

	r.setPressure(350)
	c.tickFinalVent(start.Add(1600 * time.Millisecond))
	r.pulse()
	r.expect("350 reached", PhaseDepressurising, false, false, true, true)

	r.setPressure(50)
	c.tickFinalVent(start.Add(2600 * time.Millisecond))
	r.expect("main vent - held open from a closed pulse", PhaseDepressurising, true, false, true, true)
	if r.pulse() {
		t.Error("pulsing should stop once the vent is held open")
	}
	r.expect("main vent - pulse train ended", PhaseDepressurising, true, false, true, true)

	r.setPressure(60) // a bounce back over main vent pressure doesn't resume pulsing
	c.tickFinalVent(start.Add(3600 * time.Millisecond))
	r.expect("bounce", PhaseDepressurising, true, false, true, true)

	r.setPressure(5)
	c.tickFinalVent(start.Add(4000 * time.Millisecond))
	r.expect("at idle pressure", PhaseDepressurising, true, false, true, true)

	r.setPressure(4.9)
	c.tickFinalVent(start.Add(4100 * time.Millisecond))
	r.expect("below idle pressure", PhaseComplete, false, false, false, false)

	// It runs once per fill.
	c.tickFinalVent(start.Add(time.Hour))
	r.expect("later", PhaseComplete, false, false, false, false)
}

func TestFinalVentWaitsForInactivity(t *testing.T) {
	r := newFinalVentRig(t)
	r.completeFill()
	r.c.RecordActivity()
	activity := r.c.lastActivity
	r.c.tickFinalVent(activity.Add(time.Minute - time.Second))
	r.expect("activity restarted the wait", PhaseComplete, false, false, false, false)
	r.c.tickFinalVent(activity.Add(time.Minute))
	r.expect("idle after activity", PhaseDepressurising, false, false, true, false)
}

func TestFinalVentHeldOffByManualMode(t *testing.T) {
	r := newFinalVentRig(t)
	idleFrom := r.completeFill()
	if err := r.c.SetManualMode(true); err != nil {
		t.Fatal(err)
	}
	r.c.tickFinalVent(idleFrom.Add(time.Hour))
	if got := r.c.Status().Phase; got != PhaseComplete {
		t.Fatalf("phase = %v, want the final vent held off in manual mode", got)
	}
}

// A line that doesn't repressurise (an empty last cylinder) is closed
// up again once the repressurise time is over.
func TestFinalVentEndsIfLineDoesNotRepressurise(t *testing.T) {
	r := newFinalVentRig(t)
	idleFrom := r.completeFill()
	start := idleFrom.Add(time.Minute)
	r.c.tickFinalVent(start)
	r.expect("started at 0 bar", PhaseDepressurising, false, false, true, false)
	r.setPressure(3)
	r.c.tickFinalVent(start.Add(2 * time.Second))
	r.expect("nothing to vent", PhaseComplete, false, false, false, false)
	r.setPressure(400)
	r.c.tickFinalVent(start.Add(time.Hour))
	r.expect("runs once per fill", PhaseComplete, false, false, false, false)
}

func TestFinalVentNotArmedOn350OnlySystem(t *testing.T) {
	r := newFinalVentRig(t)
	cfg := r.c.live.Snapshot()
	cfg.Nozzles.Has700Bar = false
	r.c.live = NewLiveConfig(cfg)
	r.setPressure(0)
	if err := r.c.Start(JobRequest{TargetPressureBar: 300, TargetMassKg: 999, Nozzle: Nozzle350}); err != nil {
		t.Fatal(err)
	}
	r.setPressure(320)
	r.c.superviseJob()
	if r.c.finalVentArmed {
		t.Error("final vent should not arm without the 700 bar option")
	}
}

func TestStartRefusedAndStopAllowedDuringFinalVent(t *testing.T) {
	r := newFinalVentRig(t)
	idleFrom := r.completeFill()
	r.c.tickFinalVent(idleFrom.Add(time.Minute))
	r.setPressure(650)
	r.c.tickFinalVent(idleFrom.Add(time.Minute + 2*time.Second))
	if err := r.c.Start(JobRequest{TargetPressureBar: 300, TargetMassKg: 999, Nozzle: Nozzle350}); err == nil {
		t.Fatal("Start should be refused during the final vent")
	}
	r.pulse()
	r.expect("pulsing", PhaseDepressurising, true, false, true, false)
	r.c.Stop()
	r.pulse()
	r.pulse()
	r.c.tickFinalVent(idleFrom.Add(time.Minute + 3*time.Second))
	r.expect("stopped", PhaseIdle, false, false, false, false)
}

func TestVentLedFlashesDuringFinalVent(t *testing.T) {
	r := newFinalVentRig(t)
	idleFrom := r.completeFill()
	start := idleFrom.Add(time.Minute)
	r.c.tickFinalVent(start)
	for _, x := range []struct {
		at time.Duration
		on bool
	}{{100 * time.Millisecond, true}, {499 * time.Millisecond, true}, {500 * time.Millisecond, false}, {999 * time.Millisecond, false}, {1200 * time.Millisecond, true}} {
		r.c.tickLeds(start.Add(x.at))
		if got := ledOn(t, r.io, LedVentActive); got != x.on {
			t.Errorf("vent LED at %v = %v, want %v", x.at, got, x.on)
		}
	}
}

func TestFinalVentConfigValidation(t *testing.T) {
	base := DefaultConfig()
	ms := func(n int) *int { return &n }
	for _, tc := range []struct {
		fv FinalVentConfigDTO
		ok bool
	}{
		{FinalVentConfigDTO{IdlePeriodSec: 120, MainVentPressureBar: 50, IdlePressureBar: 5}, true},
		{FinalVentConfigDTO{IdlePeriodSec: -1, MainVentPressureBar: 50, IdlePressureBar: 5}, false},
		{FinalVentConfigDTO{IdlePeriodSec: 120, MainVentPressureBar: 5, IdlePressureBar: 5}, false},
		{FinalVentConfigDTO{IdlePeriodSec: 120, MainVentPressureBar: 50, IdlePressureBar: -1}, false},
		{FinalVentConfigDTO{IdlePeriodSec: 120, RepressuriseTimeMs: ms(-1), MainVentPressureBar: 50, IdlePressureBar: 5}, false},
	} {
		dto := ToDTO(base)
		fv := tc.fv
		dto.FinalVent = &fv
		got, err := FromDTO(base, dto)
		if (err == nil) != tc.ok {
			t.Errorf("%+v: err = %v, want ok=%v", tc.fv, err, tc.ok)
		}
		if tc.ok && got.FinalVent.IdlePeriod != 2*time.Minute {
			t.Errorf("IdlePeriod = %v, want 2m", got.FinalVent.IdlePeriod)
		}
	}
	dto := ToDTO(base)
	dto.FinalVent = nil
	if got, err := FromDTO(base, dto); err != nil || got.FinalVent != base.FinalVent {
		t.Errorf("legacy config: %+v, %v - want defaults", got.FinalVent, err)
	}
}

func TestFinalVentRepressuriseTimeConfig(t *testing.T) {
	base := DefaultConfig()
	if got := base.FinalVent.RepressuriseTime; got != 2*time.Second {
		t.Errorf("default repressurise time = %v, want 2s", got)
	}
	dto := ToDTO(base)
	n := 750
	dto.FinalVent.RepressuriseTimeMs = &n
	got, err := FromDTO(base, dto)
	if err != nil || got.FinalVent.RepressuriseTime != 750*time.Millisecond {
		t.Errorf("repressurise time = %v, %v; want 750ms", got.FinalVent.RepressuriseTime, err)
	}
	// A file saved before the setting existed keeps the default.
	dto.FinalVent.RepressuriseTimeMs = nil
	if got, err := FromDTO(base, dto); err != nil || got.FinalVent.RepressuriseTime != 2*time.Second {
		t.Errorf("legacy repressurise time = %v, %v; want 2s", got.FinalVent.RepressuriseTime, err)
	}
}
