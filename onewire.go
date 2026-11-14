package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// w1DevicesPath is a var, not a const, so tests can point it at a
// temporary directory instead of the real sysfs tree.
var w1DevicesPath = "/sys/bus/w1/devices"

// DiscoverOneWireDevices lists DS18B20 (1-Wire family code 28) sensors
// currently visible on the system's bus, e.g. "28-0000123456ef", for the
// admin screen's device picker. Returns an empty slice (not an error) if
// the w1 subsystem isn't present - off-target development, or the
// w1-gpio/w1-therm kernel modules aren't loaded yet - rather than failing
// the whole config load over it.
func DiscoverOneWireDevices() []string {
	entries, err := os.ReadDir(w1DevicesPath)
	if err != nil {
		return nil
	}
	var ids []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "28-") {
			ids = append(ids, e.Name())
		}
	}
	sort.Strings(ids)
	return ids
}

// readOneWireTempC reads one DS18B20 via the kernel w1-therm driver's
// w1_slave sysfs file, which looks like:
//
//	5a 01 4b 46 7f ff 0c 10 74 : crc=74 YES
//	5a 01 4b 46 7f ff 0c 10 74 t=21625
//
// The trailing YES/NO on line 1 is the driver's own scratchpad CRC check:
// NO means a garbled read (bus noise, marginal wiring) - discard it
// rather than report a bogus temperature. Line 2's t= value is
// millidegrees C.
func readOneWireTempC(deviceID string) (float64, error) {
	data, err := os.ReadFile(filepath.Join(w1DevicesPath, deviceID, "w1_slave"))
	if err != nil {
		return 0, fmt.Errorf("read %s: %w", deviceID, err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) < 2 || !strings.HasSuffix(strings.TrimSpace(lines[0]), "YES") {
		return 0, fmt.Errorf("%s: bad CRC / no reading", deviceID)
	}
	idx := strings.Index(lines[1], "t=")
	if idx < 0 {
		return 0, fmt.Errorf("%s: unexpected w1_slave format", deviceID)
	}
	milliC, err := strconv.Atoi(strings.TrimSpace(lines[1][idx+2:]))
	if err != nil {
		return 0, fmt.Errorf("%s: parse temperature: %w", deviceID, err)
	}
	// 85.000 °C is the DS18B20's power-on reset value: the scratchpad
	// holds it (with a valid CRC) until a conversion completes, so a
	// sensor that browned out or reset mid-read reports exactly this.
	// Treat it as a failed read - a persistent one goes stale and faults
	// via SensorMaxAge, while a one-off is just skipped.
	if milliC == ds18b20PowerOnResetMilliC {
		return 0, fmt.Errorf("%s: power-on reset value (85 °C) - sensor reset or lost power", deviceID)
	}
	return float64(milliC) / 1000.0, nil
}

// ds18b20PowerOnResetMilliC is the DS18B20's power-on temperature
// register value, in the w1-therm driver's millidegrees.
const ds18b20PowerOnResetMilliC = 85000

// TemperatureModule polls DS18B20 1-Wire sensors on a timer, publishing a
// °C value per assigned SensorInput for CompositeIO to serve to the rest
// of the system. Mirrors PressureModule's live/simulation switch: while
// TempModule.LiveEnabled is on, published values come from readFn (the
// real 1-Wire bus in production); the moment it's switched off, the last
// live reading for every assigned channel is copied once into an
// editable simulated value, after which SetSimValue can adjust those
// values in real time - e.g. from admin.html - without touching any
// hardware at all.
type TemperatureModule struct {
	live   *LiveConfig
	readFn func(deviceID string) (float64, error) // swappable for tests

	mu         sync.RWMutex
	cLive      map[SensorInput]float64
	cSim       map[SensorInput]float64
	lastErr    map[SensorInput]string
	lastGood   map[SensorInput]time.Time // per-sensor time of the last successful read
	lastUpdate time.Time
	liveSince  time.Time // when live data was last switched on; zero while in simulation

	// devReadings is the latest read of every 1-Wire device seen on the
	// bus (assigned or not), keyed by device ID, so the admin screen can
	// show what any device reads before it's assigned to a channel.
	devReadings map[string]deviceReading
	discoverFn  func() []string // swappable for tests

	errLogs map[SensorInput]*errorLatch // per-sensor read failure logging, see errorLatch

	stop chan struct{}
}

// NewTemperatureModule constructs a module against live config. readFn
// reads one device's temperature - pass readOneWireTempC for the real
// driver; tests pass a fake instead.
func NewTemperatureModule(live *LiveConfig, readFn func(deviceID string) (float64, error)) *TemperatureModule {
	return &TemperatureModule{
		live:     live,
		readFn:   readFn,
		cLive:    map[SensorInput]float64{},
		cSim:     map[SensorInput]float64{},
		lastErr:  map[SensorInput]string{},
		lastGood: map[SensorInput]time.Time{},
		stop:     make(chan struct{}),

		devReadings: map[string]deviceReading{},
		discoverFn:  DiscoverOneWireDevices,
	}
}

// deviceReading is one 1-Wire device's latest read.
type deviceReading struct {
	tempC float64
	err   string
	at    time.Time
}

// Run polls for the life of the program; call it once in a goroutine.
func (m *TemperatureModule) Run() {
	wasLive := false
	for {
		select {
		case <-m.stop:
			return
		default:
		}

		cfg := m.live.Snapshot().TempModule

		if !cfg.LiveEnabled {
			if wasLive {
				m.snapshotToSim()
				log.Printf("Temperature module: live data OFF - current readings loaded into simulator")
			}
			wasLive = false
			m.mu.Lock()
			m.liveSince = time.Time{}
			m.mu.Unlock()
			time.Sleep(200 * time.Millisecond)
			continue
		}

		if !wasLive {
			log.Printf("Temperature module: live data ON")
			m.mu.Lock()
			m.liveSince = time.Now()
			m.mu.Unlock()
		}
		wasLive = true

		m.pollOnce(cfg)
		time.Sleep(cfg.PollPeriod)
	}
}

func (m *TemperatureModule) Stop() {
	close(m.stop)
}

func (m *TemperatureModule) pollOnce(cfg TempModuleConfig) {
	// Unassigned devices on the bus are read too (once each), purely
	// for the admin screen - discovered outside the lock.
	var discovered []string
	if m.discoverFn != nil {
		discovered = m.discoverFn()
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.devReadings == nil {
		m.devReadings = map[string]deviceReading{}
	}
	read := map[string]bool{}
	readDevice := func(id string) (float64, error) {
		v, err := m.readFn(id)
		r := deviceReading{tempC: v, at: time.Now()}
		if err != nil {
			r.err = err.Error()
		}
		m.devReadings[id] = r
		read[id] = true
		return v, err
	}
	for _, ch := range cfg.Channels {
		if !ch.Enabled || ch.DeviceID == "" {
			continue
		}
		v, err := readDevice(ch.DeviceID)
		m.errLog(ch.Assigned).report(fmt.Sprintf("Temperature module (1-Wire) %s [%s]", ch.Assigned, ch.DeviceID), err)
		if err != nil {
			m.lastErr[ch.Assigned] = err.Error()
			continue
		}
		m.cLive[ch.Assigned] = v
		m.lastGood[ch.Assigned] = time.Now()
		delete(m.lastErr, ch.Assigned)
	}
	for _, id := range discovered {
		if !read[id] {
			_, _ = readDevice(id)
		}
	}
	// Forget devices that have left the bus and aren't assigned.
	for id := range m.devReadings {
		if !read[id] {
			delete(m.devReadings, id)
		}
	}
	m.lastUpdate = time.Now()
}

// errLog returns sensor's errorLatch; callers hold m.mu.
func (m *TemperatureModule) errLog(sensor SensorInput) *errorLatch {
	if m.errLogs == nil {
		m.errLogs = map[SensorInput]*errorLatch{}
	}
	l, ok := m.errLogs[sensor]
	if !ok {
		l = &errorLatch{}
		m.errLogs[sensor] = l
	}
	return l
}

// snapshotToSim copies the last known live value for every assigned
// channel into the simulated set - called once, at the moment live data
// is switched off.
func (m *TemperatureModule) snapshotToSim() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, v := range m.cLive {
		m.cSim[k] = v
	}
}

func (m *TemperatureModule) assignedChannel(cfg TempModuleConfig, sensor SensorInput) (int, bool) {
	for i, ch := range cfg.Channels {
		if ch.Enabled && ch.Assigned == sensor {
			return i, true
		}
	}
	return 0, false
}

// ReadTempC returns the current value for sensor if (and only if) it's
// assigned to an enabled channel on this module; ok is false otherwise,
// so CompositeIO can fall back to the base (still-simulated) IO for
// anything not wired to this module.
func (m *TemperatureModule) ReadTempC(sensor SensorInput) (value float64, ok bool) {
	cfg := m.live.Snapshot().TempModule
	if _, assigned := m.assignedChannel(cfg, sensor); !assigned {
		return 0, false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if cfg.LiveEnabled {
		v, ok := m.cLive[sensor]
		return v, ok
	}
	v, ok := m.cSim[sensor]
	return v, ok
}

// readForIO is CompositeIO's view of a reading - see
// PressureModule.readForIO; the same rules apply to every temperature
// sensor while this module is live.
func (m *TemperatureModule) readForIO(sensor SensorInput) (value float64, handled bool, err error) {
	snap := m.live.Snapshot()
	cfg := snap.TempModule
	if !cfg.LiveEnabled {
		v, ok := m.ReadTempC(sensor)
		return v, ok, nil
	}
	idx, assigned := m.assignedChannel(cfg, sensor)
	if !assigned {
		return 0, true, msgErr("not_assigned_onewire", nil, "not assigned to an enabled 1-Wire channel")
	}
	if cfg.Channels[idx].DeviceID == "" {
		return 0, true, msgErr("no_onewire_device", nil, "no 1-Wire device selected")
	}
	maxAge := sensorMaxAge(snap.Safety.SensorMaxAge, cfg.PollPeriod)
	m.mu.RLock()
	defer m.mu.RUnlock()
	v, has := m.cLive[sensor]
	if err := liveReadingErr(has, m.lastGood[sensor], m.liveSince, maxAge, m.lastErr[sensor]); err != nil {
		return 0, true, err
	}
	return v, true, nil
}

// SetSimValue adjusts one channel's simulated value in real time (e.g.
// from an admin.html input). Returns an error if that sensor isn't
// assigned to an enabled channel, or if the module is currently live
// (simulated values only apply while live data is off).
func (m *TemperatureModule) SetSimValue(sensor SensorInput, c float64) error {
	cfg := m.live.Snapshot().TempModule
	if cfg.LiveEnabled {
		return fmt.Errorf("cannot set a simulated value while live data is on")
	}
	if _, assigned := m.assignedChannel(cfg, sensor); !assigned {
		return fmt.Errorf("%s is not assigned to an enabled channel", sensor)
	}
	m.mu.Lock()
	m.cSim[sensor] = c
	m.mu.Unlock()
	return nil
}

type TempChannelStatus struct {
	Index    int     `json:"index"`
	Enabled  bool    `json:"enabled"`
	Assigned string  `json:"assigned,omitempty"`
	DeviceID string  `json:"deviceId,omitempty"`
	TempC    float64 `json:"tempC"`
	Ok       bool    `json:"ok"`
	Error    string  `json:"error,omitempty"`
}

type TemperatureModuleStatus struct {
	LiveEnabled      bool                `json:"liveEnabled"`
	LastUpdate       *time.Time          `json:"lastUpdate,omitempty"`
	Channels         []TempChannelStatus `json:"channels"`
	AvailableDevices []string            `json:"availableDevices"`
	// Devices is the latest live read of every 1-Wire device polled
	// (assigned or merely detected); empty while live data is off.
	Devices []TempDeviceStatus `json:"devices,omitempty"`
}

// TempDeviceStatus is one 1-Wire device's latest live read. Ok is
// false if that read failed (Error says why) or is older than the
// sensor max age, in which case TempC is not to be trusted.
type TempDeviceStatus struct {
	DeviceID string  `json:"deviceId"`
	TempC    float64 `json:"tempC"`
	Ok       bool    `json:"ok"`
	Error    string  `json:"error,omitempty"`
}

func (m *TemperatureModule) Status() TemperatureModuleStatus {
	cfg := m.live.Snapshot().TempModule
	devices := DiscoverOneWireDevices()

	m.mu.RLock()
	defer m.mu.RUnlock()

	st := TemperatureModuleStatus{LiveEnabled: cfg.LiveEnabled, AvailableDevices: devices}
	if cfg.LiveEnabled {
		maxAge := sensorMaxAge(m.live.Snapshot().Safety.SensorMaxAge, cfg.PollPeriod)
		ids := make([]string, 0, len(m.devReadings))
		for id := range m.devReadings {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			r := m.devReadings[id]
			ds := TempDeviceStatus{DeviceID: id, TempC: r.tempC, Ok: r.err == "", Error: r.err}
			if ds.Ok && time.Since(r.at) > maxAge {
				ds.Ok = false
				ds.Error = fmt.Sprintf("no reading for %.1fs", time.Since(r.at).Seconds())
			}
			if !ds.Ok {
				ds.TempC = 0
			}
			st.Devices = append(st.Devices, ds)
		}
	}
	if !m.lastUpdate.IsZero() {
		t := m.lastUpdate
		st.LastUpdate = &t
	}
	for i, ch := range cfg.Channels {
		cs := TempChannelStatus{Index: i, Enabled: ch.Enabled, DeviceID: ch.DeviceID}
		if ch.Enabled {
			cs.Assigned = ch.Assigned.String()
			if cfg.LiveEnabled {
				cs.TempC, cs.Ok = m.cLive[ch.Assigned]
				if errMsg, has := m.lastErr[ch.Assigned]; has {
					cs.Error = errMsg
					cs.Ok = false
				}
			} else {
				cs.TempC, cs.Ok = m.cSim[ch.Assigned]
			}
		}
		st.Channels = append(st.Channels, cs)
	}
	return st
}
