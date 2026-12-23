package main

import (
	"errors"
	"testing"
)

// fakeGpioLines is an in-memory GpioLines for testing RelayModule without
// any real hardware or Linux ioctls.
type fakeGpioLines struct {
	bits      uint64
	closed    bool
	setErr    error
	getErr    error
	setCalls  int
	closeSeen bool
}

func (f *fakeGpioLines) SetValues(mask, bits uint64) error {
	f.setCalls++
	if f.setErr != nil {
		return f.setErr
	}
	f.bits = (f.bits &^ mask) | (bits & mask)
	return nil
}

func (f *fakeGpioLines) GetValues() (uint64, error) {
	if f.getErr != nil {
		return 0, f.getErr
	}
	return f.bits, nil
}

func (f *fakeGpioLines) Close() error {
	f.closed = true
	f.closeSeen = true
	return nil
}

func fakeOpenFn(lines *fakeGpioLines, offsets *[]int) func(string, []int, string) (GpioLines, error) {
	return func(chip string, off []int, consumer string) (GpioLines, error) {
		*offsets = append([]int{}, off...)
		return lines, nil
	}
}

func TestRelayModuleOpenLinesRequestsEveryPort(t *testing.T) {
	cfg := DefaultConfig()
	cfg.RelayModule.LiveEnabled = true
	cfg.RelayModule.Channels[0] = RelayChannelConfig{Enabled: true, Assigned: Valve1A, Port: 7}
	cfg.RelayModule.Channels[1] = RelayChannelConfig{Enabled: true, Assigned: VentValve, Port: 3}
	cfg.RelayModule.Channels[2] = RelayChannelConfig{Enabled: false, Assigned: Valve1B, Port: 9}
	for i := 3; i < RelayChannelCount; i++ {
		cfg.RelayModule.Channels[i] = RelayChannelConfig{Enabled: false}
	}
	live := NewLiveConfig(cfg)

	fake := &fakeGpioLines{}
	var openedOffsets []int
	rm := NewRelayModule(live, fakeOpenFn(fake, &openedOffsets))

	if err := rm.openLines(cfg.RelayModule); err != nil {
		t.Fatal(err)
	}
	if len(openedOffsets) != RelayPortCount {
		t.Fatalf("openedOffsets = %v, want all %d ports", openedOffsets, RelayPortCount)
	}
	// Relays 1-8 are GPA7..GPA0, relays 9-16 are GPB7..GPB0.
	want := []int{7, 6, 5, 4, 3, 2, 1, 0, 15, 14, 13, 12, 11, 10, 9, 8}
	for i, off := range openedOffsets {
		if off != want[i] {
			t.Fatalf("openedOffsets = %v, want %v", openedOffsets, want)
		}
	}

	// Each line's bit is its port: Valve1A -> bit 7, VentValve -> bit 3.
	handled, err := rm.SetRelay(Valve1A, true)
	if !handled || err != nil {
		t.Fatalf("SetRelay(Valve1A) handled=%v err=%v", handled, err)
	}
	if fake.bits != 0x80 {
		t.Errorf("bits = %#x, want 0x80", fake.bits)
	}

	handled, err = rm.SetRelay(VentValve, true)
	if !handled || err != nil {
		t.Fatalf("SetRelay(VentValve) handled=%v err=%v", handled, err)
	}
	if fake.bits != 0x88 {
		t.Errorf("bits = %#x, want 0x88", fake.bits)
	}

	// Turning Valve1A off must not disturb VentValve's bit.
	handled, err = rm.SetRelay(Valve1A, false)
	if !handled || err != nil {
		t.Fatalf("SetRelay(Valve1A off) handled=%v err=%v", handled, err)
	}
	if fake.bits != 0x8 {
		t.Errorf("bits = %#x, want 0x8 (VentValve should remain on)", fake.bits)
	}

	on, handled, err := rm.RelayState(VentValve)
	if !handled || err != nil || !on {
		t.Fatalf("RelayState(VentValve) = on=%v handled=%v err=%v, want true,true,nil", on, handled, err)
	}

	// A valve not assigned to any enabled channel must report unhandled,
	// so CompositeIO falls back to the simulator.
	if _, handled, _ := rm.RelayState(Valve2A); handled {
		t.Error("Valve2A should not be handled (no enabled channel assigns it)")
	}
}

func TestRelayModuleUnhandledWhenNotLive(t *testing.T) {
	cfg := DefaultConfig()
	cfg.RelayModule.LiveEnabled = false
	live := NewLiveConfig(cfg)

	fake := &fakeGpioLines{}
	var offsets []int
	rm := NewRelayModule(live, fakeOpenFn(fake, &offsets))
	// Never opened - Run() wouldn't call openLines while LiveEnabled=false.

	if handled, err := rm.SetRelay(Valve1A, true); handled || err != nil {
		t.Errorf("SetRelay before any open: handled=%v err=%v, want false,nil", handled, err)
	}
}

func TestRelayModulePropagatesHardwareError(t *testing.T) {
	cfg := DefaultConfig()
	cfg.RelayModule.LiveEnabled = true
	cfg.RelayModule.Channels[0] = RelayChannelConfig{Enabled: true, Assigned: Valve1A, Port: 0}
	live := NewLiveConfig(cfg)

	fake := &fakeGpioLines{setErr: errors.New("boom")}
	var offsets []int
	rm := NewRelayModule(live, fakeOpenFn(fake, &offsets))
	if err := rm.openLines(cfg.RelayModule); err != nil {
		t.Fatal(err)
	}

	handled, err := rm.SetRelay(Valve1A, true)
	if !handled {
		t.Error("expected handled=true even on a hardware error, so CompositeIO doesn't double-write")
	}
	if err == nil {
		t.Error("expected the hardware error to propagate")
	}
}

func TestRelayModuleReopensOnConfigChange(t *testing.T) {
	cfg := DefaultConfig()
	cfg.RelayModule.LiveEnabled = true
	cfg.RelayModule.Channels = [RelayChannelCount]RelayChannelConfig{
		{Enabled: true, Assigned: Valve1A, Port: 0},
	}
	live := NewLiveConfig(cfg)

	first := &fakeGpioLines{}
	var firstOffsets []int
	rm := NewRelayModule(live, fakeOpenFn(first, &firstOffsets))
	if err := rm.openLines(cfg.RelayModule); err != nil {
		t.Fatal(err)
	}
	sigBefore := rm.currentSignature()

	// Re-point Valve1A at a different port - the signature must change so
	// Run() knows to reopen rather than keep driving the old port.
	cfg2 := cfg
	cfg2.RelayModule.Channels[0].Port = 5
	if relayConfigSignature(cfg2.RelayModule) == sigBefore {
		t.Fatal("signature did not change after re-mapping a port")
	}

	second := &fakeGpioLines{}
	var secondOffsets []int
	rm.openFn = fakeOpenFn(second, &secondOffsets)
	if err := rm.openLines(cfg2.RelayModule); err != nil {
		t.Fatal(err)
	}
	if !first.closeSeen {
		t.Error("expected the old line request to be closed on reopen")
	}
	if handled, err := rm.SetRelay(Valve1A, true); !handled || err != nil {
		t.Fatalf("SetRelay(Valve1A) handled=%v err=%v", handled, err)
	}
	if second.bits != 1<<5 {
		t.Errorf("bits = %#x, want %#x (Valve1A re-mapped to port 5)", second.bits, 1<<5)
	}
}

func TestRelayModuleSetPortDrivesSparePort(t *testing.T) {
	cfg := DefaultConfig()
	cfg.RelayModule.LiveEnabled = true
	live := NewLiveConfig(cfg)

	fake := &fakeGpioLines{}
	var offsets []int
	rm := NewRelayModule(live, fakeOpenFn(fake, &offsets))
	if handled, _ := rm.SetPort(14, true); handled {
		t.Fatal("SetPort before the lines are open should be unhandled")
	}
	if err := rm.openLines(cfg.RelayModule); err != nil {
		t.Fatal(err)
	}
	if handled, err := rm.SetPort(14, true); !handled || err != nil {
		t.Fatalf("SetPort(14) handled=%v err=%v", handled, err)
	}
	if fake.bits != 1<<14 {
		t.Errorf("bits = %#x, want %#x", fake.bits, 1<<14)
	}
	if on, handled, err := rm.PortState(14); !on || !handled || err != nil {
		t.Errorf("PortState(14) = %v,%v,%v, want true,true,nil", on, handled, err)
	}
	if _, err := rm.SetPort(16, true); err == nil {
		t.Error("SetPort(16) should be refused as out of range")
	}
}
