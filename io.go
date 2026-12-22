package main

import (
	"fmt"
	"math/rand"
	"sync"
	"time"
)

// RelayOutput enumerates every relay-driven output on the skid.
type RelayOutput int

const (
	Valve1A     RelayOutput = iota // Stage 1 direction valve (energise = up stroke)
	Valve1B                        // Stage 1 secondary valve, pulsed ~500ms on direction change
	Valve2A                        // Stage 2 direction valve
	Valve2B                        // Stage 2 secondary valve, pulsed ~500ms on direction change
	VentValve                      // 700 bar vent - pulsed after every completed fill on a 700 bar capable system (see VentConfig)
	Pump1                          // Stage 1 hydraulic pump motor - on for the whole fill
	Pump2                          // Stage 2 hydraulic pump motor - on for the whole fill
	VentFan                        // Enclosure/area ventilation fan - on with either pump or hydrogen detected, off after a configurable delay once neither applies
	CoolingFan                     // Hydraulic oil cooler fan - on with either pump, or by oil temperature hysteresis (see CoolingFanConfig)
	H2Input                        // Hydrogen supply solenoid into the booster - open for the whole delivery
	H2Output700                    // Final cylinder -> 700 bar nozzle solenoid - open for a 700 bar delivery
	H2Output350                    // Final cylinder -> 350 bar nozzle solenoid - open for a 350 bar delivery
)

func (r RelayOutput) String() string {
	switch r {
	case Valve1A:
		return "Valve1A(dir)"
	case Valve1B:
		return "Valve1B(pulse)"
	case Valve2A:
		return "Valve2A(dir)"
	case Valve2B:
		return "Valve2B(pulse)"
	case VentValve:
		return "VentValve"
	case Pump1:
		return "Pump1"
	case Pump2:
		return "Pump2"
	case VentFan:
		return "VentFan"
	case CoolingFan:
		return "CoolingFan"
	case H2Input:
		return "H2Input"
	case H2Output700:
		return "H2Output700"
	case H2Output350:
		return "H2Output350"
	default:
		return "unknown"
	}
}

// ParseRelayOutput is the inverse of RelayOutput.String(), used when
// reading a valve name back out of the config file or an admin API
// request (see RelayChannelConfig).
func ParseRelayOutput(s string) (RelayOutput, bool) {
	switch s {
	case "Valve1A(dir)":
		return Valve1A, true
	case "Valve1B(pulse)":
		return Valve1B, true
	case "Valve2A(dir)":
		return Valve2A, true
	case "Valve2B(pulse)":
		return Valve2B, true
	case "VentValve":
		return VentValve, true
	case "Pump1":
		return Pump1, true
	case "Pump2":
		return Pump2, true
	case "VentFan":
		return VentFan, true
	case "CoolingFan":
		return CoolingFan, true
	case "H2Input":
		return H2Input, true
	case "H2Output700":
		return H2Output700, true
	case "H2Output350":
		return H2Output350, true
	default:
		return 0, false
	}
}

// SensorInput enumerates every pressure/temperature transmitter on the skid.
type SensorInput int

const (
	Hyd1Pressure SensorInput = iota
	Hyd2Pressure
	TankPressure       // hydrogen storage tank bank
	InterStagePressure // between stage 1 output (B) and stage 2 input (C)
	OutputPressure     // final delivery, at the nozzle
	HydOilTemp         // hydraulic oil temperature (single sensor, not per-stage)
	OutputTemp

	sensorInputCount // not a sensor - sizes per-sensor tables like SafetyConfig.Limits
)

// Label is the plain-language name used in fault messages shown to
// operators, e.g. "Hydraulic 1 pressure".
func (s SensorInput) Label() string {
	switch s {
	case Hyd1Pressure:
		return "Hydraulic 1 pressure"
	case Hyd2Pressure:
		return "Hydraulic 2 pressure"
	case TankPressure:
		return "Storage tank pressure"
	case InterStagePressure:
		return "Inter-stage pressure"
	case OutputPressure:
		return "Hydrogen output pressure"
	case HydOilTemp:
		return "Hydraulic oil temperature"
	case OutputTemp:
		return "Hydrogen output temperature"
	default:
		return s.String()
	}
}

// Unit is the engineering unit Label's readings and limits are in.
func (s SensorInput) Unit() string {
	if isTempSensor(s) {
		return "°C"
	}
	return "bar"
}

// String gives each sensor a stable, human-readable name - used in the
// JSON config file and the admin screen's channel-assignment dropdown,
// so config files stay readable and don't depend on the numeric enum
// order in this source file.
func (s SensorInput) String() string {
	switch s {
	case Hyd1Pressure:
		return "Hyd1Pressure"
	case Hyd2Pressure:
		return "Hyd2Pressure"
	case TankPressure:
		return "TankPressure"
	case InterStagePressure:
		return "InterStagePressure"
	case OutputPressure:
		return "OutputPressure"
	case HydOilTemp:
		return "HydOilTemp"
	case OutputTemp:
		return "OutputTemp"
	default:
		return "Unknown"
	}
}

// ParseSensorInput is the inverse of String(), used when reading a
// sensor name back out of the config file or an admin API request.
func ParseSensorInput(s string) (SensorInput, bool) {
	switch s {
	case "Hyd1Pressure":
		return Hyd1Pressure, true
	case "Hyd2Pressure":
		return Hyd2Pressure, true
	case "TankPressure":
		return TankPressure, true
	case "InterStagePressure":
		return InterStagePressure, true
	case "OutputPressure":
		return OutputPressure, true
	case "HydOilTemp":
		return HydOilTemp, true
	case "OutputTemp":
		return OutputTemp, true
	default:
		return 0, false
	}
}

// isPressureSensor restricts CAN pressure-module channel assignment to
// actual pressure readings (the module is a 4-20mA pressure-loop input
// module; assigning it to a temperature reading would be a
// configuration mistake worth rejecting up front).
func isPressureSensor(s SensorInput) bool {
	switch s {
	case Hyd1Pressure, Hyd2Pressure, TankPressure, InterStagePressure, OutputPressure:
		return true
	default:
		return false
	}
}

// isTempSensor restricts the 1-Wire temperature module's channel
// assignment to actual temperature readings.
func isTempSensor(s SensorInput) bool {
	switch s {
	case HydOilTemp, OutputTemp:
		return true
	default:
		return false
	}
}

// DigitalInput enumerates every digital feedback signal on the skid,
// read from the SoC's own GPIO controller (gpiochip0) rather than the
// MCP23017 relay expander the RelayOutput lines use.
type DigitalInput int

const (
	HydraulicOilLevel DigitalInput = iota // low/0 = sufficient oil; high/1 = low oil, emergency stop
	Motor1Powered                         // should read low/0 whenever Pump1 is on
	Motor2Powered                         // should read low/0 whenever Pump2 is on
	HydrogenDetected                      // hydrogen gas detector alarm contact: low/0 = clear; high/1 = hydrogen present, emergency stop and runs VentFan
	Nozzle350InUse                        // 350 bar nozzle proximity sensor: high/1 = nozzle lifted (in use); low/0 = returned to its holster
	Nozzle700InUse                        // 700 bar nozzle proximity sensor: high/1 = nozzle lifted (in use); low/0 = returned to its holster
	Motor1OverCurrent                     // hydraulic pump motor 1 over-current dry contact: 1 = tripped, emergency stop and lockout (wired normally closed, so its channel is inverted by default - see DigitalInputChannelConfig.Inverted)
	Motor2OverCurrent                     // hydraulic pump motor 2 over-current dry contact: as Motor1OverCurrent
)

// The comments above give each signal's logical meaning (1 = oil low,
// motor stopped, hydrogen detected, nozzle lifted, over current) - the
// level the controller sees after the channel's polarity is applied
// (DigitalInputChannelConfig.Inverted), which for a non-inverted
// channel is also the electrical level on the pin.

func (d DigitalInput) String() string {
	switch d {
	case HydraulicOilLevel:
		return "HydraulicOilLevel"
	case Motor1Powered:
		return "Motor1Powered"
	case Motor2Powered:
		return "Motor2Powered"
	case HydrogenDetected:
		return "HydrogenDetected"
	case Nozzle350InUse:
		return "Nozzle350InUse"
	case Nozzle700InUse:
		return "Nozzle700InUse"
	case Motor1OverCurrent:
		return "Motor1OverCurrent"
	case Motor2OverCurrent:
		return "Motor2OverCurrent"
	default:
		return "unknown"
	}
}

// ParseDigitalInput is the inverse of DigitalInput.String(), used when
// reading a signal name back out of the config file or an admin API
// request (see DigitalInputChannelConfig).
// Label is the plain-language name used in fault messages shown to
// operators, e.g. "Hydrogen detector".
func (d DigitalInput) Label() string {
	switch d {
	case HydraulicOilLevel:
		return "Hydraulic oil level switch"
	case Motor1Powered:
		return "Motor 1 running feedback"
	case Motor2Powered:
		return "Motor 2 running feedback"
	case HydrogenDetected:
		return "Hydrogen detector"
	case Nozzle350InUse:
		return "350 bar nozzle sensor"
	case Nozzle700InUse:
		return "700 bar nozzle sensor"
	case Motor1OverCurrent:
		return "Motor 1 over-current contact"
	case Motor2OverCurrent:
		return "Motor 2 over-current contact"
	default:
		return d.String()
	}
}

func ParseDigitalInput(s string) (DigitalInput, bool) {
	switch s {
	case "HydraulicOilLevel":
		return HydraulicOilLevel, true
	case "Motor1Powered":
		return Motor1Powered, true
	case "Motor2Powered":
		return Motor2Powered, true
	case "HydrogenDetected":
		return HydrogenDetected, true
	case "Nozzle350InUse":
		return Nozzle350InUse, true
	case "Nozzle700InUse":
		return Nozzle700InUse, true
	case "Motor1OverCurrent":
		return Motor1OverCurrent, true
	case "Motor2OverCurrent":
		return Motor2OverCurrent, true
	default:
		return 0, false
	}
}

// ValidLanguages are the web UI language codes the admin screen's
// language selector offers, and the only values Config.Language may
// take. The web UI (web/i18n.js) has a translation table for each of
// these; adding a language means adding it both here and there.
var ValidLanguages = map[string]bool{
	"en": true, "es": true, "fr": true, "de": true, "pt": true,
}

// IO is the hardware abstraction boundary. Everything above this
// interface (Stage, Controller, WebServer) is hardware-agnostic. To
// deploy on the real skid, write an implementation of IO that talks to
// your actual relay/IO hardware (e.g. Modbus TCP/RTU remote IO, EtherCAT,
// or direct GPIO) and pass it into NewController instead of SimulatedIO.
type IO interface {
	SetRelay(r RelayOutput, on bool) error
	RelayState(r RelayOutput) (bool, error)
	ReadPressureBar(s SensorInput) (float64, error)
	ReadTempC(s SensorInput) (float64, error)
	ReadDigitalInput(d DigitalInput) (bool, error)
	Close() error
}

// RunnableIO is an optional capability an IO implementation can support:
// being told explicitly when a fill job is actively running versus
// idle/complete/fault. Real hardware doesn't need this - pressure
// genuinely doesn't move unless the pump is actually pumping - but
// SimulatedIO's physics model has no such natural gate, so Controller
// drives it explicitly (see setIORunning in controller.go) to stop
// simulated readings drifting forever in the background between jobs.
type RunnableIO interface {
	SetRunning(running bool)
}

// RelayPortIO is an optional capability an IO implementation can
// support: driving a relay output by its expander port number rather
// than by valve, for the relay test page's spare (unassigned) ports -
// see Controller.RelayTestSet. CompositeIO implements it.
type RelayPortIO interface {
	SetRelayPort(port int, on bool) error
	RelayPortState(port int) (bool, error)
}

// FlowMeterIO is an optional capability an IO implementation can
// support: a real mass flow totalizer. SimulatedIO does NOT implement
// this - Controller type-asserts for it (mirroring setIORunning's
// RunnableIO check) and falls back to the tank pressure-differential
// estimate (see MassInVolumeKg in gas.go) whenever it's absent, or
// ReadFlowTotalKg errors (no sensor selected, not yet connected, or a
// comms fault) - see FlowModule in flowmodule.go.
type FlowMeterIO interface {
	ReadFlowTotalKg() (float64, error)
	ResetFlowTotal() error
}

var ErrSensorFault error = &msgError{Message: msg("sensor_read_fault", nil, "sensor read fault")}

// ErrSensorPending means a live module has only just started (or been
// reconfigured) and hasn't produced a first reading yet. Controller
// treats it as "not ready" - a job won't start - but not yet a fault;
// once the module's startup grace period passes without a reading, it
// reports a real error instead.
var ErrSensorPending error = &msgError{Message: msg("reading_pending", nil, "waiting for first reading")}

// liveReadingErr decides whether a live module's cached reading is
// still usable. hasValue/lastGood describe the last successful read,
// liveSince when the module last went live (zero = not yet started),
// and lastErr the most recent read error, if any, to explain a
// failure. A module that has never read anything since going live
// gets maxAge of grace (ErrSensorPending) before it counts as failed.
func liveReadingErr(hasValue bool, lastGood, liveSince time.Time, maxAge time.Duration, lastErr string) error {
	now := time.Now()
	if liveSince.IsZero() {
		return ErrSensorPending
	}
	if !hasValue || lastGood.Before(liveSince) {
		if now.Sub(liveSince) < maxAge {
			return ErrSensorPending
		}
		return withLastErr(msg("no_reading_since_live", nil, "no reading since live data was switched on"), lastErr)
	}
	if age := now.Sub(lastGood); age > maxAge {
		secs := fmt.Sprintf("%.1f", age.Seconds())
		return withLastErr(msg("no_reading_for", map[string]any{"seconds": secs}, "no reading for %ss", secs), lastErr)
	}
	return nil
}

// withLastErr turns m into an error, appending the module's most recent
// low-level error (a driver/OS string, so never itself translated) as
// its "lastError" param.
func withLastErr(m Message, lastErr string) error {
	if lastErr != "" {
		if m.Params == nil {
			m.Params = map[string]any{}
		}
		m.Params["lastError"] = msg("last_error", map[string]any{"detail": lastErr}, "; last error: %s", lastErr)
		m.Text += "; last error: " + lastErr
	}
	return &msgError{Message: m}
}

// SimulatedIO is a lightweight stand-in physics model, good enough to
// exercise the control logic, synchronisation and web UI without real
// hardware attached. It is NOT a substitute for commissioning against the
// real machine.
type SimulatedIO struct {
	mu      sync.Mutex
	relays  map[RelayOutput]bool
	leds    map[LedOutput]bool
	running bool // see RunnableIO; gates the physics below so it doesn't drift forever between jobs

	hyd1P, hyd2P  float64
	outP          float64
	tankP         float64
	temps         map[SensorInput]float64
	digitalInputs map[DigitalInput]bool

	stop chan struct{}
}

func NewSimulatedIO() *SimulatedIO {
	s := &SimulatedIO{
		relays: map[RelayOutput]bool{},
		leds:   map[LedOutput]bool{},
		hyd1P:  20, hyd2P: 20,
		outP:  5,
		tankP: 200,
		temps: map[SensorInput]float64{},
		// HydraulicOilLevel defaults to false (0/low = sufficient oil).
		// Motor1Powered/Motor2Powered start true (high = confirmed
		// stopped, matching both pumps starting off) and are kept in
		// sync with their pump's commanded state by SetRelay below (see
		// there for the active-low polarity), so a simulated run never
		// faults on its own; an admin can still override any of the
		// three via the digital input module's simulated values.
		digitalInputs: map[DigitalInput]bool{Motor1Powered: true, Motor2Powered: true},
		stop:          make(chan struct{}),
	}
	go s.run()
	return s
}

func (s *SimulatedIO) run() {
	t := time.NewTicker(50 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
			s.step()
		}
	}
}

// step crudely mimics hydraulic pressure climbing as a ram drives into the
// gas column (reset to a low value whenever the controller flips a
// direction valve, i.e. starts a fresh stroke), the output pressure
// creeping up while both stages are cycling, and it bleeding down when
// the vent valve is open. The climbing/creeping/draining parts only
// happen while s.running is true (see SetRunning) - otherwise, exactly
// like real hardware with the pump off, nothing here should be moving at
// all between jobs, no matter how long the process has been up.
func (s *SimulatedIO) step() {
	s.mu.Lock()
	defer s.mu.Unlock()
	jitter := func() float64 { return (rand.Float64() - 0.5) * 0.6 }

	if s.running {
		// Pressure only builds while the circuit's relief valve is
		// closed (Valve1B/Valve2B off) - matching the real hydraulics,
		// where an open relief valve prevents pressure from building at
		// all (homing, or waiting at the reversal barrier).
		if !s.relays[Valve1B] {
			s.hyd1P += 1.2 + jitter()
			if s.hyd1P > 220 {
				s.hyd1P = 220
			}
		}
		if !s.relays[Valve2B] {
			s.hyd2P += 1.4 + jitter()
			if s.hyd2P > 220 {
				s.hyd2P = 220
			}
		}

		if s.outP < 720 {
			s.outP += 0.08
		}
		if s.tankP > 5 {
			s.tankP -= 0.002
		}
	} else if s.outP > 0 {
		// Release the delivery hose pressure back toward atmospheric
		// once a fill stops, regardless of nozzle. On a real 700 bar
		// fill this already happens because Controller actually opens
		// the vent valve; there's no equivalent real step for 350 bar
		// (the nozzle just disconnects), so this simulates the same
		// release in test mode for both, rather than leaving the
		// simulated reading stuck wherever the fill ended.
		s.outP -= 3
		if s.outP < 0 {
			s.outP = 0
		}
	}
	s.temps[HydOilTemp] = 41 + jitter()
	s.temps[OutputTemp] = 30 + jitter()
}

// SetRunning implements RunnableIO - see that interface's doc comment.
func (s *SimulatedIO) SetRunning(running bool) {
	s.mu.Lock()
	s.running = running
	s.mu.Unlock()
}

func (s *SimulatedIO) SetRelay(r RelayOutput, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	wasOn := s.relays[r]
	s.relays[r] = on
	// A direction-valve change resets the corresponding hydraulic
	// pressure, simulating the ram starting a fresh stroke.
	if r == Valve1A && wasOn != on {
		s.hyd1P = 15
	}
	if r == Valve2A && wasOn != on {
		s.hyd2P = 15
	}
	// Simulate a healthy motor: its powered-feedback input is active-low
	// (low while running, high while stopped), so it tracks the inverse
	// of the pump command instantly - a normal simulated run doesn't
	// trip the pump/motor mismatch fault on its own. An admin can still
	// override this via the digital input module's own simulated values
	// (see DigitalInputModule.SetSimValue) to exercise the fault
	// deliberately.
	if r == Pump1 {
		s.digitalInputs[Motor1Powered] = !on
	}
	if r == Pump2 {
		s.digitalInputs[Motor2Powered] = !on
	}
	return nil
}

// SetLed/LedState implement LedIO for the simulator.
func (s *SimulatedIO) SetLed(l LedOutput, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.leds[l] = on
	return nil
}

func (s *SimulatedIO) LedState(l LedOutput) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.leds[l], nil
}

func (s *SimulatedIO) RelayState(r RelayOutput) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.relays[r], nil
}

func (s *SimulatedIO) ReadPressureBar(sn SensorInput) (float64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch sn {
	case Hyd1Pressure:
		return s.hyd1P, nil
	case Hyd2Pressure:
		return s.hyd2P, nil
	case TankPressure:
		return s.tankP, nil
	case OutputPressure:
		return s.outP, nil
	case InterStagePressure:
		return s.outP * 0.5, nil
	default:
		return 0, ErrSensorFault
	}
}

func (s *SimulatedIO) ReadTempC(sn SensorInput) (float64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.temps[sn]; ok {
		return v, nil
	}
	return 20, nil
}

func (s *SimulatedIO) ReadDigitalInput(d DigitalInput) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.digitalInputs[d], nil
}

func (s *SimulatedIO) Close() error {
	close(s.stop)
	return nil
}
