package main

import (
	"testing"
	"time"
)

func TestPollOnceParsesAndCalibratesAgainstConfirmedFrames(t *testing.T) {
	cfg := DefaultConfig()
	cfg.CanModule.LiveEnabled = true
	live := NewLiveConfig(cfg)
	pm := NewPressureModule(live, nil)

	fake := &fakeCanTransport{
		toRecv: []CanFrame{
			// channel0=0, channel1=0x8000 (mid-scale), channel2=0xFFFF (full-scale)
			{ID: cfg.CanModule.ResponseID, Len: 8, Data: [8]byte{0x02, 0x00, 0x00, 0x00, 0x80, 0x00, 0xFF, 0xFF}},
			// channel3=0, channel4=0, channel5=0 (spare/disabled, ignored)
			{ID: cfg.CanModule.ResponseID, Len: 8, Data: [8]byte{0x02, 0x03, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00}},
		},
	}
	pm.transport = fake
	pm.pollOnce(cfg.CanModule)

	if len(fake.sent) != 1 {
		t.Fatalf("expected exactly 1 request sent, got %d", len(fake.sent))
	}
	if fake.sent[0].ID != 0x101 || fake.sent[0].Data[2] != 0x06 {
		t.Errorf("unexpected request sent: %+v", fake.sent[0])
	}

	// Channel 0 -> Hyd1Pressure, raw 0 -> calibrated 0 bar.
	v, ok := pm.ReadPressureBar(Hyd1Pressure)
	if !ok || v != 0 {
		t.Errorf("Hyd1Pressure = %v, ok=%v; want 0, true", v, ok)
	}

	// Channel 1 -> Hyd2Pressure, raw 0x8000 (~half of 65535) -> ~125 of 0..250 bar.
	v2, ok2 := pm.ReadPressureBar(Hyd2Pressure)
	if !ok2 {
		t.Fatal("Hyd2Pressure not ok")
	}
	if v2 < 124 || v2 > 126 {
		t.Errorf("Hyd2Pressure = %v, want ~125", v2)
	}

	// Channel 2 -> TankPressure, raw 0xFFFF (full scale) -> 300 bar.
	v3, ok3 := pm.ReadPressureBar(TankPressure)
	if !ok3 || v3 != 300 {
		t.Errorf("TankPressure = %v, ok=%v; want 300, true", v3, ok3)
	}

	// A sensor not on this module at all must report not-ok, so
	// CompositeIO knows to fall back to the base simulated IO.
	if _, ok := pm.ReadPressureBar(HydOilTemp); ok {
		t.Error("HydOilTemp should not be reported as assigned to the CAN module")
	}

	st := pm.Status()
	if !st.CommsOK {
		t.Errorf("expected CommsOK after a clean poll, lastErr=%q", st.LastError)
	}
}

func TestPollOnceIgnoresFramesWithWrongIDOrFuncCode(t *testing.T) {
	cfg := DefaultConfig()
	cfg.CanModule.LiveEnabled = true
	live := NewLiveConfig(cfg)
	pm := NewPressureModule(live, nil)

	fake := &fakeCanTransport{
		toRecv: []CanFrame{
			{ID: 0x999, Len: 8, Data: [8]byte{0x02, 0x00, 0, 0, 0, 0, 0, 0}},                    // wrong ID, ignored
			{ID: cfg.CanModule.ResponseID, Len: 8, Data: [8]byte{0x05, 0x00, 0, 0, 0, 0, 0, 0}}, // wrong func code, ignored
			{ID: cfg.CanModule.ResponseID, Len: 8, Data: [8]byte{0x02, 0x00, 0, 10, 0, 0, 0, 0}},
			{ID: cfg.CanModule.ResponseID, Len: 8, Data: [8]byte{0x02, 0x03, 0, 0, 0, 0, 0, 0}},
		},
	}
	pm.transport = fake
	pm.pollOnce(cfg.CanModule)

	v, ok := pm.ReadPressureBar(Hyd1Pressure)
	if !ok {
		t.Fatal("expected a value despite noise frames")
	}
	// raw=10 on default 0..65535 -> 0..250 bar calibration is ~0.0000... bar, just check it's tiny and non-negative.
	if v < 0 || v > 1 {
		t.Errorf("Hyd1Pressure = %v, want a small value near 0", v)
	}
}

func TestPollOnceTimesOutCleanly(t *testing.T) {
	cfg := DefaultConfig()
	cfg.CanModule.ResponseTimeout = 0 // force immediate timeout, no frames needed
	live := NewLiveConfig(cfg)
	pm := NewPressureModule(live, nil)

	fake := &fakeCanTransport{} // no frames queued
	pm.transport = fake
	pm.pollOnce(cfg.CanModule)

	st := pm.Status()
	if st.CommsOK {
		t.Error("expected CommsOK=false after a timeout with no response frames")
	}
	if st.LastError == "" {
		t.Error("expected a non-empty LastError after a timeout")
	}
}

func TestLiveToSimSnapshotThenAdjustable(t *testing.T) {
	cfg := DefaultConfig()
	cfg.CanModule.LiveEnabled = true
	live := NewLiveConfig(cfg)
	pm := NewPressureModule(live, nil)

	// Simulate a prior live reading.
	pm.barLive[TankPressure] = 42.5

	// Flip to simulation mode - snapshotToSim happens once, exactly as
	// Run() does on the true->false transition.
	c := live.Snapshot()
	c.CanModule.LiveEnabled = false
	live.Set(c)
	pm.snapshotToSim()

	v, ok := pm.ReadPressureBar(TankPressure)
	if !ok || v != 42.5 {
		t.Fatalf("expected the snapshotted 42.5 in sim mode, got %v ok=%v", v, ok)
	}

	if err := pm.SetSimValue(TankPressure, 99); err != nil {
		t.Fatal(err)
	}
	v2, _ := pm.ReadPressureBar(TankPressure)
	if v2 != 99 {
		t.Fatalf("expected the adjusted 99 after SetSimValue, got %v", v2)
	}

	// Setting a sim value while live is a mistake the API should reject.
	c2 := live.Snapshot()
	c2.CanModule.LiveEnabled = true
	live.Set(c2)
	if err := pm.SetSimValue(TankPressure, 1); err == nil {
		t.Error("expected an error setting a simulated value while live is on")
	}
}

func TestSetSimValueRejectsUnassignedSensor(t *testing.T) {
	cfg := DefaultConfig()
	cfg.CanModule.LiveEnabled = false
	live := NewLiveConfig(cfg)
	pm := NewPressureModule(live, nil)

	if err := pm.SetSimValue(HydOilTemp, 20); err == nil {
		t.Error("expected an error setting a sim value for a sensor not assigned to this module")
	}
}

// While live, Status reports every channel's raw value (enabled or not)
// and whether it's a current reading - what the admin screen shows
// against each channel row.
func TestPressureStatusReportsPerChannelLiveReading(t *testing.T) {
	cfg := DefaultConfig()
	cfg.CanModule.LiveEnabled = true
	cfg.CanModule.Channels[5].Enabled = false
	live := NewLiveConfig(cfg)
	pm := NewPressureModule(live, nil)

	// Before any reading: not ok, and says why.
	pm.liveSince = time.Now().Add(-time.Minute)
	for _, ch := range pm.Status().Channels {
		if ch.Ok || ch.Error == "" {
			t.Fatalf("channel %d before a reading = %+v, want not ok with a reason", ch.Index, ch)
		}
	}

	pm.transport = &fakeCanTransport{toRecv: []CanFrame{
		{ID: cfg.CanModule.ResponseID, Len: 8, Data: [8]byte{0x02, 0x00, 0x00, 0x01, 0x00, 0x02, 0x00, 0x03}},
		{ID: cfg.CanModule.ResponseID, Len: 8, Data: [8]byte{0x02, 0x03, 0x00, 0x04, 0x00, 0x05, 0x12, 0x34}},
	}}
	pm.pollOnce(cfg.CanModule)
	st := pm.Status()
	for i, ch := range st.Channels {
		if !ch.Ok || ch.Error != "" {
			t.Errorf("channel %d = %+v, want ok", i, ch)
		}
	}
	if st.Channels[5].Enabled || st.Channels[5].Raw != 0x1234 {
		t.Errorf("disabled channel 5 = %+v, want its raw value 0x1234 reported", st.Channels[5])
	}

	// A reading older than the sensor max age is reported as stale.
	pm.lastUpdate = time.Now().Add(-time.Minute)
	if ch := pm.Status().Channels[0]; ch.Ok || ch.Error == "" {
		t.Errorf("stale channel 0 = %+v, want not ok with a reason", ch)
	}
}

// A 4-20mA loop reading below 3.6 mA (wire break) or above 21 mA (short
// circuit) makes that pressure sensor unreadable, with the calibration
// points taken as 4 mA and 20 mA.
func TestPressureLoopFaultDetection(t *testing.T) {
	cfg := DefaultConfig()
	cfg.CanModule.LiveEnabled = true
	// Channel 0 (Hyd1Pressure): 4 mA = raw 4000 = 0 bar, 20 mA = raw 20000 = 250 bar.
	cfg.CanModule.Channels[0].CalLowRaw, cfg.CanModule.Channels[0].CalLowBar = 4000, 0
	cfg.CanModule.Channels[0].CalHighRaw, cfg.CanModule.Channels[0].CalHighBar = 20000, 250
	pm := NewPressureModule(NewLiveConfig(cfg), nil)
	pm.liveSince = time.Now().Add(-time.Minute)

	for _, tc := range []struct {
		raw      int
		wantCode string // "" = a good reading
	}{
		{0, "loop_wire_break"},    // 0 mA - wire break
		{3599, "loop_wire_break"}, // 3.599 mA
		{3600, ""},                // exactly 3.6 mA is still allowed
		{4000, ""},                // 4 mA, 0 bar
		{20000, ""},               // 20 mA, full scale
		{21000, ""},               // exactly 21 mA
		{21001, "loop_over_range"},
		{65535, "loop_over_range"},
	} {
		pm.mu.Lock()
		pm.raw[0] = tc.raw
		pm.barLive[Hyd1Pressure] = cfg.CanModule.Channels[0].ToBar(tc.raw)
		pm.lastUpdate = time.Now()
		pm.mu.Unlock()

		_, handled, err := pm.readForIO(Hyd1Pressure)
		if !handled {
			t.Fatalf("raw %d: not handled", tc.raw)
		}
		if got := ""; err != nil {
			got = messageOf(err).Code
			if got != tc.wantCode {
				t.Errorf("raw %d: error %v (code %q), want %q", tc.raw, err, got, tc.wantCode)
			}
		} else if tc.wantCode != "" {
			t.Errorf("raw %d: no error, want %q", tc.raw, tc.wantCode)
		}
	}
}

// The loop check uses each row's own calibration, including an inverted
// one (raw falls as pressure rises).
func TestLoopMilliAmpsFollowsCalibration(t *testing.T) {
	ch := CanChannelConfig{CalLowRaw: 50000, CalHighRaw: 10000}
	if mA := ch.LoopMilliAmps(50000); mA != 4 {
		t.Errorf("low point = %v mA, want 4", mA)
	}
	if mA := ch.LoopMilliAmps(10000); mA != 20 {
		t.Errorf("high point = %v mA, want 20", mA)
	}
	if err := loopSignalErr(ch, 60000); err == nil { // 0 mA side
		t.Error("expected a wire break beyond the low point")
	}
}
