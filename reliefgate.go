package main

import "sync"

// reliefGateIO sits between the controller/stages and the hardware and
// enforces one rule on every relay command: a stage's relief solenoid
// (Stage1/Stage2 ReliefRelay, normally Valve1B/Valve2B) is only ever
// energised while that stage's pump motor (Pump1/Pump2) is commanded on.
//
// The rest of the code keeps asking for the relief state it wants
// (open for homing, the reversal barrier, manual mode's safe state...);
// the gate remembers that request and passes it through only while the
// pump runs. Turning a pump on applies the remembered request; turning
// it off de-energises the relief solenoid straight after the pump.
//
// Only SetRelay is intercepted; every other IO method goes straight to
// the wrapped IO. Optional capabilities (LedIO, RunnableIO, ...) must be
// type-asserted on the wrapped IO (Controller.raw), not on the gate.
type reliefGateIO struct {
	IO
	live *LiveConfig

	mu         sync.Mutex
	bypass     bool // relay test mode: every command passes straight through
	pumpOn     [2]bool
	reliefWant map[RelayOutput]bool
}

// setBypass turns the gate off (true) for relay test mode, where every
// relay follows its button. Pump states are still tracked meanwhile.
func (g *reliefGateIO) setBypass(on bool) {
	g.mu.Lock()
	g.bypass = on
	g.mu.Unlock()
}

func newReliefGateIO(live *LiveConfig, io IO) *reliefGateIO {
	return &reliefGateIO{IO: io, live: live, reliefWant: map[RelayOutput]bool{}}
}

// stagePump is the pump motor relay that drives stage i (0 = Stage 1).
var stagePump = [2]RelayOutput{Pump1, Pump2}

// reliefRelays returns the configured relief relay for each stage.
func (g *reliefGateIO) reliefRelays() [2]RelayOutput {
	cfg := g.live.Snapshot()
	return [2]RelayOutput{cfg.Stage1.ReliefRelay, cfg.Stage2.ReliefRelay}
}

func (g *reliefGateIO) SetRelay(r RelayOutput, on bool) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.bypass {
		for i, p := range stagePump {
			if r == p {
				g.pumpOn[i] = on
			}
		}
		return g.IO.SetRelay(r, on)
	}
	relief := g.reliefRelays()
	for i := range relief {
		if r == relief[i] {
			g.reliefWant[r] = on
			return g.IO.SetRelay(r, on && g.pumpOn[i])
		}
	}
	for i, p := range stagePump {
		if r == p {
			err := g.IO.SetRelay(r, on)
			g.pumpOn[i] = on
			if rerr := g.IO.SetRelay(relief[i], on && g.reliefWant[relief[i]]); err == nil {
				err = rerr
			}
			return err
		}
	}
	return g.IO.SetRelay(r, on)
}
