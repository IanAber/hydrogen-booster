package main

import (
	"fmt"
	"log"
	"math"
	"sync"
	"time"
)

// PressureModule drives the 6-channel 4-20mA CAN pressure input module:
// on a timer, it sends the "read all channels" request, parses the
// response frames, applies each channel's two-point linear calibration,
// and publishes a bar value per assigned SensorInput for CompositeIO to
// serve to the rest of the control system.
//
// It also implements the live/simulation switch described on the admin
// screen: while CanModule.LiveEnabled is on, published values come from
// the CAN bus and the socket is kept open; the moment it's switched off,
// the last live reading for every assigned channel is copied once into
// an editable simulated value (and the socket is released), after which
// SetSimValue can adjust those values in real time - e.g. from
// admin.html sliders - without touching the bus at all.
type PressureModule struct {
	live      *LiveConfig
	transport CanTransport // only touched by the Run goroutine; nil whenever not live
	openFn    func(ifaceName string) (CanTransport, error)

	mu         sync.RWMutex
	raw        [CanChannelCount]int
	barLive    map[SensorInput]float64
	barSim     map[SensorInput]float64
	commsOK    bool
	lastErr    string
	lastUpdate time.Time
	liveSince  time.Time // when live data was last switched on; zero while in simulation

	errLog errorLatch // logs comms failures once each, and their recovery

	stop chan struct{}
}

// NewPressureModule constructs a module against live config. openFn
// opens the transport for a given interface name - pass OpenSocketCAN
// for the real driver; tests pass a fake instead.
func NewPressureModule(live *LiveConfig, openFn func(ifaceName string) (CanTransport, error)) *PressureModule {
	return &PressureModule{
		live:    live,
		openFn:  openFn,
		barLive: map[SensorInput]float64{},
		barSim:  map[SensorInput]float64{},
		stop:    make(chan struct{}),
	}
}

// Run polls for the life of the program; call it once in a goroutine.
// It only opens the CAN socket while LiveEnabled is on, and releases it
// the moment simulation mode is switched on, so a machine that never
// enables live data (e.g. during development, or before the CAN wiring
// is commissioned) never needs can0 to exist at all.
func (m *PressureModule) Run() {
	currentIface := ""
	wasLive := false

	for {
		select {
		case <-m.stop:
			return
		default:
		}

		cfg := m.live.Snapshot().CanModule

		if !cfg.LiveEnabled {
			if wasLive {
				m.snapshotToSim()
				log.Printf("Pressure module: live data OFF - current readings loaded into simulator")
			}
			wasLive = false
			m.mu.Lock()
			m.liveSince = time.Time{}
			m.mu.Unlock()
			if m.transport != nil {
				_ = m.transport.Close()
				m.transport = nil
				currentIface = ""
			}
			time.Sleep(100 * time.Millisecond)
			continue
		}

		m.mu.Lock()
		if m.liveSince.IsZero() {
			m.liveSince = time.Now()
		}
		m.mu.Unlock()

		if m.transport == nil || cfg.Interface != currentIface {
			t, err := m.openFn(cfg.Interface)
			if err != nil {
				m.recordError(fmt.Errorf("open %s: %w", cfg.Interface, err))
				time.Sleep(1 * time.Second)
				continue
			}
			m.transport = t
			currentIface = cfg.Interface
			log.Printf("Pressure module: opened CAN interface %s", cfg.Interface)
		}

		if !wasLive {
			log.Printf("Pressure module: live data ON")
		}
		wasLive = true

		m.pollOnce(cfg)
		time.Sleep(cfg.PollPeriod)
	}
}

func (m *PressureModule) Stop() {
	close(m.stop)
	if m.transport != nil {
		_ = m.transport.Close()
	}
}

func (m *PressureModule) pollOnce(cfg CanModuleConfig) {
	if err := m.transport.Send(BuildReadAllRequest(cfg)); err != nil {
		m.recordError(fmt.Errorf("send: %w", err))
		return
	}

	var raw [CanChannelCount]int
	received := 0
	needed := (cfg.ChannelCount + 2) / 3
	deadline := time.Now().Add(cfg.ResponseTimeout)

	for received < needed {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			m.recordError(fmt.Errorf("timed out waiting for response (%d/%d frames)", received, needed))
			return
		}
		f, err := m.transport.Recv(remaining)
		if err != nil {
			m.recordError(fmt.Errorf("recv: %w", err))
			return
		}
		if f.ID != cfg.ResponseID {
			continue
		}
		pr, err := ParseResponseFrame(f)
		if err != nil || pr.FuncCode != cfg.FunctionCode {
			continue
		}
		for i, v := range pr.Values {
			idx := pr.Offset + i
			if idx >= 0 && idx < cfg.ChannelCount {
				raw[idx] = v
			}
		}
		received++
	}

	m.mu.Lock()
	m.raw = raw
	for i := 0; i < cfg.ChannelCount && i < len(cfg.Channels); i++ {
		ch := cfg.Channels[i]
		if !ch.Enabled {
			continue
		}
		m.barLive[ch.Assigned] = ch.ToBar(raw[i])
	}
	m.commsOK = true
	m.lastErr = ""
	m.lastUpdate = time.Now()
	m.mu.Unlock()
	m.errLog.report("Pressure module (CAN)", nil)
}

func (m *PressureModule) recordError(err error) {
	m.mu.Lock()
	m.commsOK = false
	m.lastErr = err.Error()
	m.mu.Unlock()
	m.errLog.report("Pressure module (CAN)", err)
}

// snapshotToSim copies the last known live bar value for every assigned
// channel into the simulated set - called once, at the moment live data
// is switched off.
func (m *PressureModule) snapshotToSim() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, v := range m.barLive {
		m.barSim[k] = v
	}
}

func (m *PressureModule) assignedChannel(cfg CanModuleConfig, sensor SensorInput) (int, bool) {
	for i := 0; i < cfg.ChannelCount && i < len(cfg.Channels); i++ {
		if cfg.Channels[i].Enabled && cfg.Channels[i].Assigned == sensor {
			return i, true
		}
	}
	return 0, false
}

// ReadPressureBar returns the current value for sensor if (and only if)
// it's assigned to an enabled channel on this module; ok is false
// otherwise, so CompositeIO can fall back to the base (still-simulated)
// IO for anything not wired to this module.
func (m *PressureModule) ReadPressureBar(sensor SensorInput) (value float64, ok bool) {
	cfg := m.live.Snapshot().CanModule
	if _, assigned := m.assignedChannel(cfg, sensor); !assigned {
		return 0, false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if cfg.LiveEnabled {
		v, ok := m.barLive[sensor]
		return v, ok
	}
	v, ok := m.barSim[sensor]
	return v, ok
}

// readForIO is CompositeIO's view of a reading: handled reports
// whether this module is responsible for sensor (so CompositeIO must
// not fall back to the simulator), and err why a handled reading isn't
// usable. While live, the module is responsible for every pressure
// sensor - one that's unassigned, never read, or stale is an error,
// never a simulated stand-in. In simulation it behaves exactly like
// ReadPressureBar.
func (m *PressureModule) readForIO(sensor SensorInput) (value float64, handled bool, err error) {
	snap := m.live.Snapshot()
	cfg := snap.CanModule
	if !cfg.LiveEnabled {
		v, ok := m.ReadPressureBar(sensor)
		return v, ok, nil
	}
	idx, assigned := m.assignedChannel(cfg, sensor)
	if !assigned {
		return 0, true, msgErr("not_assigned_can", nil, "not assigned to an enabled CAN input channel")
	}
	maxAge := sensorMaxAge(snap.Safety.SensorMaxAge, cfg.PollPeriod+cfg.ResponseTimeout)
	m.mu.RLock()
	defer m.mu.RUnlock()
	v, has := m.barLive[sensor]
	if err := liveReadingErr(has, m.lastUpdate, m.liveSince, maxAge, m.lastErr); err != nil {
		return 0, true, err
	}
	if err := loopSignalErr(cfg.Channels[idx], m.raw[idx]); err != nil {
		return 0, true, err
	}
	return v, true, nil
}

// 4-20mA loop fault thresholds (NAMUR NE43): a healthy transmitter
// stays within 3.8-20.5 mA, so below 3.6 mA means a broken wire or dead
// transmitter and above 21 mA a short circuit or failed transmitter.
const (
	loopMinMilliAmps = 3.6
	loopMaxMilliAmps = 21.0
)

// LoopMilliAmps converts a raw reading to loop current, taking this
// channel's calibration points to be 4 mA (low) and 20 mA (high).
func (c CanChannelConfig) LoopMilliAmps(raw int) float64 {
	if c.CalHighRaw == c.CalLowRaw {
		return math.NaN()
	}
	return 4 + 16*float64(raw-c.CalLowRaw)/float64(c.CalHighRaw-c.CalLowRaw)
}

// loopSignalErr reports a 4-20mA loop fault on ch's raw reading - the
// value it converts to is meaningless, so the sensor counts as
// unreadable (an emergency stop and a latched pressure sensor fault).
func loopSignalErr(ch CanChannelConfig, raw int) error {
	mA := ch.LoopMilliAmps(raw)
	if math.IsNaN(mA) {
		return nil // no usable calibration - config validation refuses this anyway
	}
	params := map[string]any{"mA": fmt.Sprintf("%.2f", mA)}
	switch {
	case mA < loopMinMilliAmps:
		return msgErr("loop_wire_break", params, "signal %.2f mA is below %.1f mA - wire break or failed transmitter", mA, loopMinMilliAmps)
	case mA > loopMaxMilliAmps:
		return msgErr("loop_over_range", params, "signal %.2f mA is above %.1f mA - short circuit or failed transmitter", mA, loopMaxMilliAmps)
	}
	return nil
}

// SetSimValue adjusts one channel's simulated value in real time (e.g.
// from an admin.html slider). Returns an error if that sensor isn't
// assigned to an enabled channel, or if the module is currently live
// (simulated values only apply while live data is off).
func (m *PressureModule) SetSimValue(sensor SensorInput, bar float64) error {
	cfg := m.live.Snapshot().CanModule
	if cfg.LiveEnabled {
		return fmt.Errorf("cannot set a simulated value while live data is on")
	}
	if _, assigned := m.assignedChannel(cfg, sensor); !assigned {
		return fmt.Errorf("%s is not assigned to an enabled channel", sensor)
	}
	m.mu.Lock()
	m.barSim[sensor] = bar
	m.mu.Unlock()
	return nil
}

type PressureChannelStatus struct {
	Index    int     `json:"index"`
	Enabled  bool    `json:"enabled"`
	Assigned string  `json:"assigned,omitempty"`
	Raw      int     `json:"raw"`
	Bar      float64 `json:"bar"`
	// Ok/Error (live data only): whether Raw is a current reading from
	// the bus - false while waiting for the first response, or once the
	// last good one is older than the sensor max age. Raw is reported
	// for every channel while live, enabled or not, so an unassigned
	// input's signal can be checked before it's put into service.
	Ok    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

type PressureModuleStatus struct {
	Interface   string                  `json:"interface"`
	LiveEnabled bool                    `json:"liveEnabled"`
	CommsOK     bool                    `json:"commsOk"`
	LastError   string                  `json:"lastError,omitempty"`
	LastUpdate  *time.Time              `json:"lastUpdate,omitempty"`
	Channels    []PressureChannelStatus `json:"channels"`
}

func (m *PressureModule) Status() PressureModuleStatus {
	snap := m.live.Snapshot()
	cfg := snap.CanModule
	m.mu.RLock()
	defer m.mu.RUnlock()

	st := PressureModuleStatus{
		Interface: cfg.Interface, LiveEnabled: cfg.LiveEnabled,
		CommsOK: m.commsOK, LastError: m.lastErr,
	}
	if !m.lastUpdate.IsZero() {
		t := m.lastUpdate
		st.LastUpdate = &t
	}
	var liveErr error
	if cfg.LiveEnabled {
		maxAge := sensorMaxAge(snap.Safety.SensorMaxAge, cfg.PollPeriod+cfg.ResponseTimeout)
		liveErr = liveReadingErr(!m.lastUpdate.IsZero(), m.lastUpdate, m.liveSince, maxAge, m.lastErr)
	}
	for i := 0; i < cfg.ChannelCount && i < len(cfg.Channels); i++ {
		ch := cfg.Channels[i]
		cs := PressureChannelStatus{Index: i, Enabled: ch.Enabled}
		if cfg.LiveEnabled {
			cs.Raw = m.raw[i]
			cs.Ok = liveErr == nil
			if liveErr != nil {
				cs.Error = messageOf(liveErr).Text
			}
		}
		if ch.Enabled {
			cs.Assigned = ch.Assigned.String()
			cs.Raw = m.raw[i]
			if cfg.LiveEnabled {
				cs.Bar = m.barLive[ch.Assigned]
			} else {
				cs.Bar = m.barSim[ch.Assigned]
			}
		}
		st.Channels = append(st.Channels, cs)
	}
	return st
}
