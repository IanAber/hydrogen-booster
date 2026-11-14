package main

import (
	"errors"
	"testing"
)

// A temperature or pressure sensor going bad mid-fill stops the
// delivery, and the lockout holds even once the sensor reads again -
// until an operator clears the fault.
func TestSensorFaultStopsDeliveryAndLocksOut(t *testing.T) {
	for _, tc := range []struct {
		name     string
		bad      func(*sensorFaultIO)
		fix      func(*sensorFaultIO)
		pressure bool // which lockout flag/message to expect
	}{
		{"temp unreadable",
			func(io *sensorFaultIO) { io.badSensor[OutputTemp] = errors.New("power-on reset value (85 °C)") },
			func(io *sensorFaultIO) { delete(io.badSensor, OutputTemp) }, false},
		{"temp out of range",
			func(io *sensorFaultIO) { io.setTemp(HydOilTemp, -55) },
			func(io *sensorFaultIO) { io.setTemp(HydOilTemp, 30) }, false},
		{"pressure unreadable",
			func(io *sensorFaultIO) { io.badSensor[InterStagePressure] = errors.New("recv: timeout") },
			func(io *sensorFaultIO) { delete(io.badSensor, InterStagePressure) }, true},
		{"pressure out of range",
			func(io *sensorFaultIO) { io.setTankPressure(-50) }, // broken 4-20mA loop reads far below zero
			func(io *sensorFaultIO) { io.setTankPressure(200) }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, io := newSensorFaultController(t, DefaultConfig())
			job := JobRequest{TargetPressureBar: 300, TargetMassKg: 1, Nozzle: Nozzle350}
			if err := c.Start(job); err != nil {
				t.Fatal(err)
			}

			tc.bad(io)
			c.superviseSafety()
			st := c.Status()
			if st.Phase != PhaseFault || st.Running || st.TempSensorLockout == tc.pressure || st.PressureSensorLockout != tc.pressure {
				t.Fatalf("phase=%v running=%v temp lockout=%v pressure lockout=%v, want a latched fault of the right kind",
					st.Phase, st.Running, st.TempSensorLockout, st.PressureSensorLockout)
			}
			for _, r := range []RelayOutput{Pump1, Pump2, H2Input, H2Output350, H2Output700} {
				if on, _ := io.RelayState(r); on {
					t.Errorf("%v still on after the sensor fault", r)
				}
			}

			tc.fix(io) // sensor comes back on its own
			c.superviseSafety()
			want := "temp_sensor_lockout"
			if tc.pressure {
				want = "pressure_sensor_lockout"
			}
			if err := c.Start(job); errCode(err) != want {
				t.Fatalf("Start after recovery = %v, want %s", err, want)
			}

			c.ClearFault()
			if st := c.Status(); st.TempSensorLockout || st.PressureSensorLockout {
				t.Fatal("lockout should clear with the fault")
			}
			if err := c.Start(job); err != nil {
				t.Fatalf("Start after operator clear: %v", err)
			}
		})
	}
}

// Clearing while the sensor is still bad just re-faults on the next
// safety check - the lockout can't be dodged.
func TestTempSensorLockoutReturnsIfStillBad(t *testing.T) {
	c, io := newSensorFaultController(t, DefaultConfig())
	io.badSensor[HydOilTemp] = errors.New("no reading for 16.0s")
	c.superviseSafety()
	c.ClearFault()
	c.superviseSafety()
	if !c.Status().TempSensorLockout {
		t.Fatal("lockout should be back while the sensor is still bad")
	}
}

// Faults that aren't a pressure or temperature sensor keep their
// existing behaviour: no lockout.
func TestOtherFaultIsNotSensorLockout(t *testing.T) {
	c, io := newSensorFaultController(t, DefaultConfig())
	io.badDigital[HydrogenDetected] = errors.New("GPIO read failed")
	c.superviseSafety()
	if st := c.Status(); st.Phase != PhaseFault || st.TempSensorLockout || st.PressureSensorLockout {
		t.Fatalf("phase=%v lockouts=%v/%v, want a fault without a sensor lockout", st.Phase, st.TempSensorLockout, st.PressureSensorLockout)
	}
}

func (f *sensorFaultIO) setTemp(sn SensorInput, v float64) {
	f.SimulatedIO.mu.Lock()
	defer f.SimulatedIO.mu.Unlock()
	f.SimulatedIO.temps[sn] = v
}

func (f *sensorFaultIO) setTankPressure(v float64) {
	f.SimulatedIO.mu.Lock()
	defer f.SimulatedIO.mu.Unlock()
	f.SimulatedIO.tankP = v
}
