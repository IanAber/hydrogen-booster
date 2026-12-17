package main

import (
	"errors"
	"testing"
)

// A motor over-current trip mid-fill stops the booster and locks out
// delivery, even once the contact resets, until an operator clears it.
func TestMotorOverCurrentStopsDeliveryAndLocksOut(t *testing.T) {
	for _, motor := range []DigitalInput{Motor1OverCurrent, Motor2OverCurrent} {
		t.Run(motor.String(), func(t *testing.T) {
			c, io := newSensorFaultController(t, DefaultConfig())
			job := JobRequest{TargetPressureBar: 300, TargetMassKg: 1, Nozzle: Nozzle350}
			if err := c.Start(job); err != nil {
				t.Fatal(err)
			}

			io.setDigital(motor, true)
			c.superviseSafety()
			st := c.Status()
			if st.Phase != PhaseFault || st.Running || !st.MotorOverCurrentLockout {
				t.Fatalf("phase=%v running=%v lockout=%v, want a latched over-current fault", st.Phase, st.Running, st.MotorOverCurrentLockout)
			}
			if len(st.FaultDetails) == 0 || st.FaultDetails[0].Code != "emergency_stop" {
				t.Fatalf("faults = %+v, want an emergency stop", st.FaultDetails)
			}
			if reason, _ := st.FaultDetails[0].Params["reason"].(Message); reason.Code != "motor_overcurrent" {
				t.Fatalf("fault reason = %+v, want motor_overcurrent", reason)
			}
			for _, r := range []RelayOutput{Pump1, Pump2, H2Input, H2Output350, H2Output700} {
				if on, _ := io.RelayState(r); on {
					t.Errorf("%v still on after the over-current fault", r)
				}
			}

			io.setDigital(motor, false) // overload reset
			c.superviseSafety()
			if err := c.Start(job); errCode(err) != "motor_overcurrent_lockout" {
				t.Fatalf("Start after reset = %v, want motor_overcurrent_lockout", err)
			}

			c.ClearFault()
			if c.Status().MotorOverCurrentLockout {
				t.Fatal("lockout should clear with the fault")
			}
			if err := c.Start(job); err != nil {
				t.Fatalf("Start after operator clear: %v", err)
			}
		})
	}
}

// Clearing the fault while the contact is still tripped doesn't let a
// fill start.
func TestMotorOverCurrentStillTrippedRefusesStart(t *testing.T) {
	c, io := newSensorFaultController(t, DefaultConfig())
	io.setDigital(Motor2OverCurrent, true)
	c.superviseSafety()
	c.ClearFault()
	job := JobRequest{TargetPressureBar: 300, TargetMassKg: 1, Nozzle: Nozzle350}
	if err := c.Start(job); errCode(err) != "motor_overcurrent_active" {
		t.Fatalf("Start = %v, want motor_overcurrent_active", err)
	}
	c.superviseSafety()
	if !c.Status().MotorOverCurrentLockout {
		t.Fatal("lockout should be back while the contact is still tripped")
	}
}

// An over-current input that can't be read locks out delivery too.
func TestMotorOverCurrentUnreadableLocksOut(t *testing.T) {
	c, io := newSensorFaultController(t, DefaultConfig())
	io.badDigital[Motor1OverCurrent] = errors.New("GPIO read failed")
	c.superviseSafety()
	if st := c.Status(); st.Phase != PhaseFault || !st.MotorOverCurrentLockout {
		t.Fatalf("phase=%v lockout=%v, want a latched fault", st.Phase, st.MotorOverCurrentLockout)
	}
}

// Other faults don't set the over-current lockout.
func TestOtherFaultIsNotMotorOverCurrentLockout(t *testing.T) {
	c, io := newSensorFaultController(t, DefaultConfig())
	io.setDigital(HydraulicOilLevel, true)
	c.superviseSafety()
	if st := c.Status(); st.Phase != PhaseFault || st.MotorOverCurrentLockout {
		t.Fatalf("phase=%v lockout=%v, want a fault without the over-current lockout", st.Phase, st.MotorOverCurrentLockout)
	}
}

// By default both over-current contacts share Input-8 as a normally
// closed contact: the line is requested once, a closed (high) contact
// reads OK and an open (low) one trips both motors.
func TestDefaultOverCurrentInputsShareInvertedLine(t *testing.T) {
	cfg := DefaultConfig()
	cfg.DigitalInputModule.LiveEnabled = true
	live := NewLiveConfig(cfg)
	fake := &fakeDigitalInputLines{}
	var offsets []int
	dim := NewDigitalInputModule(live, fakeDigitalOpenFn(fake, &offsets))
	if err := dim.openLines(cfg.DigitalInputModule); err != nil {
		t.Fatal(err)
	}
	bit := -1
	for i, off := range offsets {
		if off == 16 {
			if bit >= 0 {
				t.Fatalf("offsets = %v, line 16 requested twice", offsets)
			}
			bit = i
		}
	}
	if bit < 0 {
		t.Fatalf("offsets = %v, want line 16", offsets)
	}

	fake.bits = 1 << uint(bit) // contact closed
	for _, d := range []DigitalInput{Motor1OverCurrent, Motor2OverCurrent} {
		if v, _, err := dim.readForIO(d); err != nil || v {
			t.Errorf("%v with contact closed = %v, %v; want not tripped", d, v, err)
		}
	}
	fake.bits = 0 // contact open
	for _, d := range []DigitalInput{Motor1OverCurrent, Motor2OverCurrent} {
		if v, _, err := dim.readForIO(d); err != nil || !v {
			t.Errorf("%v with contact open = %v, %v; want tripped", d, v, err)
		}
		if v, ok := dim.ReadDigitalInput(d); !ok || !v {
			t.Errorf("ReadDigitalInput(%v) with contact open = %v, %v; want tripped", d, v, ok)
		}
	}
	for _, ch := range dim.Status().Channels {
		if ch.Assigned == Motor1OverCurrent.String() && (!ch.High || ch.PinHigh || !ch.Inverted) {
			t.Errorf("status = %+v, want tripped with the pin low", ch)
		}
	}
}

// Polarity is configurable on every input, not just over-current.
func TestDigitalInputPolarityAppliesToAnySignal(t *testing.T) {
	cfg := DefaultConfig()
	cfg.DigitalInputModule.LiveEnabled = true
	cfg.DigitalInputModule.Channels[0].Inverted = true // HydraulicOilLevel
	live := NewLiveConfig(cfg)
	fake := &fakeDigitalInputLines{}
	var offsets []int
	dim := NewDigitalInputModule(live, fakeDigitalOpenFn(fake, &offsets))
	if err := dim.openLines(cfg.DigitalInputModule); err != nil {
		t.Fatal(err)
	}
	fake.bits = 0
	if v, _ := dim.ReadDigitalInput(HydraulicOilLevel); !v {
		t.Error("inverted oil level switch with a low pin should read oil low")
	}
	if v, _ := dim.ReadDigitalInput(HydrogenDetected); v {
		t.Error("non-inverted hydrogen detector with a low pin should read clear")
	}
}

func TestOverCurrentInputSharingRules(t *testing.T) {
	base := DefaultConfig()
	index := func(d DigitalInputModuleConfigDTO, name string) int {
		for i, ch := range d.Channels {
			if ch.Assigned == name {
				return i
			}
		}
		t.Fatalf("%s not in default config", name)
		return -1
	}

	t.Run("over-current pair on separate inputs", func(t *testing.T) {
		d := digitalInputModuleToDTO(base.DigitalInputModule)
		d.Channels[index(d, "Nozzle700InUse")].Enabled = false
		d.Channels[index(d, "Motor2OverCurrent")].Port = 13
		if _, err := digitalInputModuleFromDTO(base.DigitalInputModule, d); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("over-current pair with different polarity", func(t *testing.T) {
		d := digitalInputModuleToDTO(base.DigitalInputModule)
		d.Channels[index(d, "Motor2OverCurrent")].Inverted = false
		if _, err := digitalInputModuleFromDTO(base.DigitalInputModule, d); err == nil {
			t.Fatal("two polarities on one shared input should be refused")
		}
	})
	t.Run("other signal on the over-current input", func(t *testing.T) {
		d := digitalInputModuleToDTO(base.DigitalInputModule)
		d.Channels[index(d, "HydrogenDetected")].Port = 16
		d.Channels[index(d, "HydrogenDetected")].Inverted = true
		if _, err := digitalInputModuleFromDTO(base.DigitalInputModule, d); err == nil {
			t.Fatal("only the over-current contacts may share an input")
		}
	})
}

func (f *sensorFaultIO) setDigital(d DigitalInput, v bool) {
	f.SimulatedIO.mu.Lock()
	defer f.SimulatedIO.mu.Unlock()
	f.SimulatedIO.digitalInputs[d] = v
}
