package main

import (
	"strings"
	"testing"
	"time"
)

func ledOn(t *testing.T, io LedIO, l LedOutput) bool {
	t.Helper()
	on, err := io.LedState(l)
	if err != nil {
		t.Fatal(err)
	}
	return on
}

func TestLedsFollowDeliveryState(t *testing.T) {
	live := NewLiveConfig(DefaultConfig())
	io := NewSimulatedIO()
	defer io.Close()
	c := NewController(live, io)
	stepVentPulsesByHand(c)

	check := func(stage string, inlet, b350, b700, vent bool) {
		t.Helper()
		c.tickLeds(time.Now())
		got := []bool{ledOn(t, io, LedH2Inlet), ledOn(t, io, Led350Active), ledOn(t, io, Led700Active), ledOn(t, io, LedVentActive)}
		want := []bool{inlet, b350, b700, vent}
		for i := range got {
			if got[i] != want[i] {
				t.Errorf("%s: %v = %v, want %v", stage, allLeds[i], got[i], want[i])
			}
		}
	}

	check("idle", false, false, false, false)
	completeFillTo := func(n NozzleSize) {
		if err := c.Start(JobRequest{TargetPressureBar: 6, TargetMassKg: 999, Nozzle: n}); err != nil {
			t.Fatal(err)
		}
	}
	completeFillTo(Nozzle700)
	check("filling 700", true, false, true, false)
	for i := 0; i < 60; i++ {
		io.step()
	}
	c.superviseJob()
	check("venting", false, false, false, true)
	// The vent LED stays on while the valve is closed between pulses too.
	c.ventPulseStep(c.ventPulseGen) // open
	c.ventPulseStep(c.ventPulseGen) // closed
	if on, _ := io.RelayState(VentValve); on {
		t.Fatal("expected the vent valve closed between pulses")
	}
	check("venting, valve closed", false, false, false, true)
	c.Stop()
	check("stopped", false, false, false, false)

	completeFillTo(Nozzle350)
	check("filling 350", true, true, false, false)
}

func TestLedConfigRejectsSharedOutput(t *testing.T) {
	base := DefaultConfig()
	dto := ToDTO(base)
	dto.LedModule.Leds[1].Port = dto.LedModule.Leds[0].Port
	_, err := FromDTO(base, dto)
	if err == nil || !strings.Contains(err.Error(), "Output 0") {
		t.Fatalf("err = %v, want a duplicate-output error naming Output 0", err)
	}

	// An unassigned LED doesn't claim its port.
	dto = ToDTO(base)
	dto.LedModule.Leds[1].Port = dto.LedModule.Leds[0].Port
	dto.LedModule.Leds[1].Enabled = false
	if _, err := FromDTO(base, dto); err != nil {
		t.Fatalf("disabled LED sharing a port should be allowed: %v", err)
	}
}

func TestLedConfigRejectsNonOutputLine(t *testing.T) {
	base := DefaultConfig()
	dto := ToDTO(base)
	dto.LedModule.Leds[0].Port = 18 // not wired to an output connector
	if _, err := FromDTO(base, dto); err == nil {
		t.Fatal("expected GPIO18 to be rejected")
	}
}

func TestLedConfigRoundTripAndLegacy(t *testing.T) {
	base := DefaultConfig()
	dto := ToDTO(base)
	dto.LedModule.Leds[3].Port = 26
	dto.LedModule.LiveEnabled = true
	got, err := FromDTO(base, dto)
	if err != nil {
		t.Fatal(err)
	}
	if got.LedModule.Leds[LedVentActive].Port != 26 || !got.LedModule.LiveEnabled {
		t.Errorf("LedModule = %+v", got.LedModule)
	}

	// A config file from before the LEDs existed keeps the defaults.
	dto = ToDTO(base)
	dto.LedModule = nil
	got, err = FromDTO(base, dto)
	if err != nil {
		t.Fatal(err)
	}
	if got.LedModule != base.LedModule {
		t.Errorf("legacy LedModule = %+v, want defaults", got.LedModule)
	}
}

func TestLedModuleDrivesAssignedLines(t *testing.T) {
	cfg := DefaultConfig()
	cfg.LedModule.LiveEnabled = true
	cfg.LedModule.Leds[Led350Active].Enabled = false
	live := NewLiveConfig(cfg)
	fake := &fakeGpioLines{}
	var offsets []int
	m := NewLedModule(live, fakeOpenFn(fake, &offsets))
	if err := m.openLines(cfg.LedModule); err != nil {
		t.Fatal(err)
	}
	if want := []int{17, 20, 21}; len(offsets) != 3 || offsets[0] != want[0] || offsets[1] != want[1] || offsets[2] != want[2] {
		t.Fatalf("offsets = %v, want %v", offsets, want)
	}
	if handled, err := m.SetLed(LedVentActive, true); !handled || err != nil {
		t.Fatalf("SetLed handled=%v err=%v", handled, err)
	}
	if fake.bits != 0x4 {
		t.Errorf("bits = %#x, want 0x4 (vent LED is the third requested line)", fake.bits)
	}
	if handled, _ := m.SetLed(Led350Active, true); handled {
		t.Error("an unassigned LED should be left to the simulator")
	}
}
