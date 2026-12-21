package main

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// LiveConfig holds the operating configuration behind a read/write mutex
// so it can be safely read on every control-loop tick and updated at any
// time - e.g. from the admin web interface - without restarting the
// program. Config contains only value types (no slices/maps/pointers),
// so Snapshot() returning a copy is cheap and safe to call as often as
// needed.
type LiveConfig struct {
	mu  sync.RWMutex
	cfg Config
}

func NewLiveConfig(initial Config) *LiveConfig {
	return &LiveConfig{cfg: initial}
}

func (l *LiveConfig) Snapshot() Config {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.cfg
}

func (l *LiveConfig) Set(c Config) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cfg = c
}

// ---------------------------------------------------------------------
// Web-editable configuration DTO
//
// Only timing and pressure/temperature limits are exposed here for
// on-the-fly editing from the admin screen. Relay and sensor channel
// *assignments* (which physical output/input each field refers to) are
// wiring, not tuning, and are deliberately left out - change those in
// config.go and restart if the physical wiring changes.
// ---------------------------------------------------------------------

type StageConfigDTO struct {
	Name                  string  `json:"name"`
	MinStrokeTimeMs       int     `json:"minStrokeTimeMs"`
	MaxStrokeTimeMs       int     `json:"maxStrokeTimeMs"`
	SpikeDeltaBar         float64 `json:"spikeDeltaBar"`
	SpikeWindowMs         int     `json:"spikeWindowMs"`
	ReverseDelayMs        int     `json:"reverseDelayMs"`
	PressureFilterSamples int     `json:"pressureFilterSamples"`
}

type SensorLimitDTO struct {
	Sensor string  `json:"sensor"` // sensor name (see io.go SensorInput.String)
	Min    float64 `json:"min"`
	Max    float64 `json:"max"`
}

type SafetyConfigDTO struct {
	SensorLimits   []SensorLimitDTO `json:"sensorLimits"`
	SensorMaxAgeMs int              `json:"sensorMaxAgeMs"`

	// Single max limits from config files saved before per-sensor
	// limits existed - read only to migrate those files (see
	// safetyFromDTO), never written back out.
	MaxHydraulicPressureBar *float64 `json:"maxHydraulicPressureBar,omitempty"`
	MaxHydrogenPressureBar  *float64 `json:"maxHydrogenPressureBar,omitempty"`
	MaxTempC                *float64 `json:"maxTempC,omitempty"`
}

type TankConfigDTO struct {
	VolumeLitres       float64 `json:"volumeLitres"`
	NominalPressureBar float64 `json:"nominalPressureBar"`
	NominalTempC       float64 `json:"nominalTempC"`
}

// VentConfigDTO's fields are pointers so a config file saved before
// they existed keeps the defaults rather than failing validation on
// missing (zero) values. (Older fields - durationMs, pulsePeriodMs,
// dutyCyclePercent - are ignored when loaded.)
type VentConfigDTO struct {
	OnTimeMs        *int     `json:"onTimeMs,omitempty"`
	OffTimeMs       *int     `json:"offTimeMs,omitempty"`
	SlowPressureBar *float64 `json:"slowPressureBar,omitempty"`
	SlowOnTimeMs    *int     `json:"slowOnTimeMs,omitempty"`
	SlowOffTimeMs   *int     `json:"slowOffTimeMs,omitempty"`
	OpenPressureBar *float64 `json:"openPressureBar,omitempty"`
	EndPressureBar  *float64 `json:"endPressureBar,omitempty"`
	MaxTimeSec      *int     `json:"maxTimeSec,omitempty"`
}

// checkVentPulseTime checks a vent pulse on/off time: a whole multiple
// of VentPulseStep, and at least VentSolenoidMinTime - except that an
// off time may be 0 (vent held open).
func checkVentPulseTime(name string, d time.Duration, on bool) error {
	step, min := int(VentPulseStep/time.Millisecond), int(VentSolenoidMinTime/time.Millisecond)
	if d%VentPulseStep != 0 {
		return fmt.Errorf("%s must be a multiple of %d ms", name, step)
	}
	if on && d < VentSolenoidMinTime {
		return fmt.Errorf("%s must be at least %d ms - the vent solenoid needs that long to react", name, min)
	}
	if !on && d != 0 && d < VentSolenoidMinTime {
		return fmt.Errorf("%s must be 0 (held open) or at least %d ms - the vent solenoid needs that long to react", name, min)
	}
	return nil
}

// ventFromDTO validates and merges the post-fill vent's DTO onto base.
func ventFromDTO(base VentConfig, dto VentConfigDTO) (VentConfig, error) {
	out := base
	ms := func(dst *time.Duration, v *int) {
		if v != nil {
			*dst = time.Duration(*v) * time.Millisecond
		}
	}
	bar := func(dst *float64, v *float64) {
		if v != nil {
			*dst = *v
		}
	}
	ms(&out.OnTime, dto.OnTimeMs)
	ms(&out.OffTime, dto.OffTimeMs)
	ms(&out.SlowOnTime, dto.SlowOnTimeMs)
	ms(&out.SlowOffTime, dto.SlowOffTimeMs)
	bar(&out.SlowPressureBar, dto.SlowPressureBar)
	bar(&out.OpenPressureBar, dto.OpenPressureBar)
	bar(&out.EndPressureBar, dto.EndPressureBar)
	if dto.MaxTimeSec != nil {
		out.MaxTime = time.Duration(*dto.MaxTimeSec) * time.Second
	}
	for _, pt := range []struct {
		name string
		d    time.Duration
		on   bool
	}{
		{"vent pulse on time", out.OnTime, true},
		{"vent pulse off time", out.OffTime, false},
		{"vent slow pulse on time", out.SlowOnTime, true},
		{"vent slow pulse off time", out.SlowOffTime, false},
	} {
		if err := checkVentPulseTime(pt.name, pt.d, pt.on); err != nil {
			return base, err
		}
	}
	switch {
	case out.EndPressureBar < 0:
		return base, fmt.Errorf("vent final pressure cannot be negative")
	case out.OpenPressureBar <= out.EndPressureBar:
		return base, fmt.Errorf("vent third stage pressure must be above the final pressure")
	case out.SlowPressureBar <= out.OpenPressureBar:
		return base, fmt.Errorf("vent intermediate pressure must be above the third stage pressure")
	case out.MaxTime <= 0:
		return base, fmt.Errorf("vent maximum time must be greater than zero")
	}
	return out, nil
}

// FinalVentConfigDTO is a pointer in ConfigDTO so a config file saved
// before the final vent existed keeps its defaults.
type FinalVentConfigDTO struct {
	IdlePeriodSec int `json:"idlePeriodSec"`
	// RepressuriseTimeMs is a pointer so a config file saved before it
	// existed keeps the default.
	RepressuriseTimeMs  *int    `json:"repressuriseTimeMs,omitempty"`
	MainVentPressureBar float64 `json:"mainVentPressureBar"`
	IdlePressureBar     float64 `json:"idlePressureBar"`
}

type VentFanConfigDTO struct {
	OffDelayMs int `json:"offDelayMs"`
}

type CoolingFanConfigDTO struct {
	SetpointC float64 `json:"setpointC"`
}

type HomingConfigDTO struct {
	DurationMs int `json:"durationMs"`
}

type CanChannelConfigDTO struct {
	Enabled    bool    `json:"enabled"`
	Assigned   string  `json:"assigned,omitempty"` // sensor name (see io.go SensorInput.String); empty when not Enabled
	CalLowRaw  int     `json:"calLowRaw"`
	CalLowBar  float64 `json:"calLowBar"`
	CalHighRaw int     `json:"calHighRaw"`
	CalHighBar float64 `json:"calHighBar"`
}

type CanModuleConfigDTO struct {
	Interface         string                `json:"interface"`
	RequestID         string                `json:"requestId"`  // hex, e.g. "0x101"
	ResponseID        string                `json:"responseId"` // hex, e.g. "0x001"
	FunctionCode      int                   `json:"functionCode"`
	PollPeriodMs      int                   `json:"pollPeriodMs"`
	ResponseTimeoutMs int                   `json:"responseTimeoutMs"`
	LiveEnabled       bool                  `json:"liveEnabled"`
	Channels          []CanChannelConfigDTO `json:"channels"`
}

type TempChannelConfigDTO struct {
	Enabled  bool   `json:"enabled"`
	Assigned string `json:"assigned,omitempty"` // sensor name (see io.go SensorInput.String); empty when not Enabled
	DeviceID string `json:"deviceId,omitempty"` // 1-Wire ROM ID, e.g. "28-0000123456ef"
}

type TempModuleConfigDTO struct {
	PollPeriodMs int                    `json:"pollPeriodMs"`
	LiveEnabled  bool                   `json:"liveEnabled"`
	Channels     []TempChannelConfigDTO `json:"channels"`
}

type RelayChannelConfigDTO struct {
	Enabled  bool   `json:"enabled"`
	Assigned string `json:"assigned,omitempty"` // valve name (see io.go RelayOutput.String); empty when not Enabled
	Port     int    `json:"port"`
}

type RelayModuleConfigDTO struct {
	Chip        string                  `json:"chip"`
	LiveEnabled bool                    `json:"liveEnabled"`
	Channels    []RelayChannelConfigDTO `json:"channels"`
}

type DigitalInputChannelConfigDTO struct {
	Enabled  bool   `json:"enabled"`
	Assigned string `json:"assigned,omitempty"` // signal name (see io.go DigitalInput.String); empty when not Enabled
	Port     int    `json:"port"`
	Inverted bool   `json:"inverted,omitempty"` // see DigitalInputChannelConfig.Inverted
}

type DigitalInputModuleConfigDTO struct {
	Chip        string                         `json:"chip"`
	LiveEnabled bool                           `json:"liveEnabled"`
	Channels    []DigitalInputChannelConfigDTO `json:"channels"`
}

// FlowModuleConfigDTO has no "assigned channel" concept like the modules
// above - there's exactly one flow sensor, selected (or not) by
// SensorType itself; see FlowModuleConfig's doc comment in config.go
// for why there's no separate LiveEnabled field.
type FlowModuleConfigDTO struct {
	SensorType   string `json:"sensorType"`
	Port         string `json:"port"`
	BaudRate     int    `json:"baudRate"`
	UseRS485     bool   `json:"useRs485"`
	Address      int    `json:"address"`
	Unit         string `json:"unit"`
	PollPeriodMs int    `json:"pollPeriodMs"`
}

type ConfigDTO struct {
	SystemName                  string                      `json:"systemName"`
	Language                    string                      `json:"language"`
	MassMeasurementEnabled      bool                        `json:"massMeasurementEnabled"`
	Nozzles                     NozzleConfigDTO             `json:"nozzles"`
	PollPeriodMs                int                         `json:"pollPeriodMs"`
	Stage1                      StageConfigDTO              `json:"stage1"`
	Stage2                      StageConfigDTO              `json:"stage2"`
	Homing                      HomingConfigDTO             `json:"homing"`
	PressureBlankTimeMs         int                         `json:"pressureBlankTimeMs"`
	OutputPressureFilterSamples int                         `json:"outputPressureFilterSamples"`
	Safety                      SafetyConfigDTO             `json:"safety"`
	Tank                        TankConfigDTO               `json:"tank"`
	Vent                        VentConfigDTO               `json:"vent"`
	FinalVent                   *FinalVentConfigDTO         `json:"finalVent,omitempty"`
	VentFan                     VentFanConfigDTO            `json:"ventFan"`
	CoolingFan                  CoolingFanConfigDTO         `json:"coolingFan"`
	CanModule                   CanModuleConfigDTO          `json:"canModule"`
	TempModule                  TempModuleConfigDTO         `json:"tempModule"`
	RelayModule                 RelayModuleConfigDTO        `json:"relayModule"`
	DigitalInputModule          DigitalInputModuleConfigDTO `json:"digitalInputModule"`
	// LedModule is a pointer so a config file saved before the LEDs
	// existed keeps the default LED wiring.
	LedModule  *LedModuleConfigDTO `json:"ledModule,omitempty"`
	FlowModule FlowModuleConfigDTO `json:"flowModule"`
}

// NozzleConfigDTO's Has700Bar is a pointer so a config file saved
// before this setting existed (no "has700Bar" key) keeps the default of
// true rather than reading as false.
type NozzleConfigDTO struct {
	Has700Bar      *bool `json:"has700Bar,omitempty"`
	SensorsEnabled bool  `json:"sensorsEnabled"`
}

func stageToDTO(s StageConfig) StageConfigDTO {
	return StageConfigDTO{
		Name:                  s.Name,
		MinStrokeTimeMs:       int(s.MinStrokeTime / time.Millisecond),
		MaxStrokeTimeMs:       int(s.MaxStrokeTime / time.Millisecond),
		SpikeDeltaBar:         s.SpikeDeltaBar,
		SpikeWindowMs:         int(s.SpikeWindow / time.Millisecond),
		ReverseDelayMs:        int(s.ReverseDelay / time.Millisecond),
		PressureFilterSamples: s.PressureFilterSamples,
	}
}

// formatCanID/parseCanID round-trip a CAN arbitration ID through a hex
// string ("0x101") in the JSON config file and admin screen, matching
// how they're written with cansend/candump.
func formatCanID(id uint32) string { return fmt.Sprintf("0x%X", id) }

func parseCanID(s string) (uint32, error) {
	v, err := strconv.ParseUint(strings.TrimSpace(s), 0, 32) // base 0: accepts "0x101" or "257"
	if err != nil {
		return 0, fmt.Errorf("invalid CAN ID %q: %w", s, err)
	}
	return uint32(v), nil
}

func canModuleToDTO(c CanModuleConfig) CanModuleConfigDTO {
	dto := CanModuleConfigDTO{
		Interface:         c.Interface,
		RequestID:         formatCanID(c.RequestID),
		ResponseID:        formatCanID(c.ResponseID),
		FunctionCode:      int(c.FunctionCode),
		PollPeriodMs:      int(c.PollPeriod / time.Millisecond),
		ResponseTimeoutMs: int(c.ResponseTimeout / time.Millisecond),
		LiveEnabled:       c.LiveEnabled,
	}
	for _, ch := range c.Channels {
		assigned := ""
		if ch.Enabled {
			assigned = ch.Assigned.String()
		}
		dto.Channels = append(dto.Channels, CanChannelConfigDTO{
			Enabled: ch.Enabled, Assigned: assigned,
			CalLowRaw: ch.CalLowRaw, CalLowBar: ch.CalLowBar,
			CalHighRaw: ch.CalHighRaw, CalHighBar: ch.CalHighBar,
		})
	}
	return dto
}

func tempModuleToDTO(c TempModuleConfig) TempModuleConfigDTO {
	dto := TempModuleConfigDTO{
		PollPeriodMs: int(c.PollPeriod / time.Millisecond),
		LiveEnabled:  c.LiveEnabled,
	}
	for _, ch := range c.Channels {
		assigned := ""
		if ch.Enabled {
			assigned = ch.Assigned.String()
		}
		dto.Channels = append(dto.Channels, TempChannelConfigDTO{
			Enabled: ch.Enabled, Assigned: assigned, DeviceID: ch.DeviceID,
		})
	}
	return dto
}

func relayModuleToDTO(c RelayModuleConfig) RelayModuleConfigDTO {
	dto := RelayModuleConfigDTO{Chip: c.Chip, LiveEnabled: c.LiveEnabled}
	for _, ch := range c.Channels {
		assigned := ""
		if ch.Enabled {
			assigned = ch.Assigned.String()
		}
		dto.Channels = append(dto.Channels, RelayChannelConfigDTO{
			Enabled: ch.Enabled, Assigned: assigned, Port: ch.Port,
		})
	}
	return dto
}

func safetyToDTO(c SafetyConfig) SafetyConfigDTO {
	dto := SafetyConfigDTO{SensorMaxAgeMs: int(c.SensorMaxAge / time.Millisecond)}
	for _, sn := range allLimitSensors {
		l := c.Limits[sn]
		dto.SensorLimits = append(dto.SensorLimits, SensorLimitDTO{Sensor: sn.String(), Min: l.Min, Max: l.Max})
	}
	return dto
}

// safetyFromDTO validates and merges the safety section. Limits start
// from base, so a sensor missing from dto.SensorLimits keeps its
// current range; a config file saved before per-sensor limits existed
// has its old single max limits copied onto the matching sensors first.
func safetyFromDTO(base SafetyConfig, dto SafetyConfigDTO) (SafetyConfig, error) {
	if dto.SensorMaxAgeMs < 0 {
		return base, fmt.Errorf("sensor max age cannot be negative")
	}
	out := base
	out.SensorMaxAge = time.Duration(dto.SensorMaxAgeMs) * time.Millisecond

	if v := dto.MaxHydraulicPressureBar; v != nil {
		out.Limits[Hyd1Pressure].Max = *v
		out.Limits[Hyd2Pressure].Max = *v
	}
	if v := dto.MaxHydrogenPressureBar; v != nil {
		out.Limits[OutputPressure].Max = *v
	}
	if v := dto.MaxTempC; v != nil {
		for _, sn := range allTempSensors {
			out.Limits[sn].Max = *v
		}
	}

	seen := map[SensorInput]bool{}
	for _, l := range dto.SensorLimits {
		sn, ok := ParseSensorInput(l.Sensor)
		if !ok {
			return base, fmt.Errorf("sensor limits: %q is not a valid sensor", l.Sensor)
		}
		if seen[sn] {
			return base, fmt.Errorf("sensor limits: %s is listed more than once", sn)
		}
		seen[sn] = true
		out.Limits[sn] = SensorLimit{Min: l.Min, Max: l.Max}
	}
	for _, sn := range allLimitSensors {
		if l := out.Limits[sn]; l.Min >= l.Max {
			return base, fmt.Errorf("%s: minimum (%g %s) must be below maximum (%g %s)", sn.Label(), l.Min, sn.Unit(), l.Max, sn.Unit())
		}
	}
	return out, nil
}

// LedChannelConfigDTO names its LED (LedOutput.String) rather than
// relying on list order, so the saved file stays readable.
type LedChannelConfigDTO struct {
	Led     string `json:"led"`
	Enabled bool   `json:"enabled"`
	Port    int    `json:"port"`
}

type LedModuleConfigDTO struct {
	Chip        string                `json:"chip"`
	LiveEnabled bool                  `json:"liveEnabled"`
	Leds        []LedChannelConfigDTO `json:"leds"`
}

func ledModuleToDTO(c LedModuleConfig) *LedModuleConfigDTO {
	dto := &LedModuleConfigDTO{Chip: c.Chip, LiveEnabled: c.LiveEnabled}
	for _, l := range allLeds {
		ch := c.Leds[l]
		dto.Leds = append(dto.Leds, LedChannelConfigDTO{Led: l.String(), Enabled: ch.Enabled, Port: ch.Port})
	}
	return dto
}

// ledModuleFromDTO validates and merges the LED outputs' DTO. Each
// assigned LED must use one of the board's digital output lines, and no
// two LEDs may share one. An LED missing from the list keeps its
// current setting.
func ledModuleFromDTO(base LedModuleConfig, dto *LedModuleConfigDTO) (LedModuleConfig, error) {
	if dto == nil {
		return base, nil
	}
	if strings.TrimSpace(dto.Chip) == "" {
		return base, fmt.Errorf("LED output GPIO chip path cannot be empty")
	}
	out := base
	out.Chip = strings.TrimSpace(dto.Chip)
	out.LiveEnabled = dto.LiveEnabled
	seenLed := map[LedOutput]bool{}
	for _, chDto := range dto.Leds {
		l, ok := ParseLedOutput(chDto.Led)
		if !ok {
			return base, fmt.Errorf("unknown LED %q", chDto.Led)
		}
		if seenLed[l] {
			return base, fmt.Errorf("LED %s is listed more than once", l)
		}
		seenLed[l] = true
		ch := LedChannelConfig{Enabled: chDto.Enabled, Port: chDto.Port}
		if ch.Enabled && !validDigitalOutputPorts[ch.Port] {
			return base, fmt.Errorf("LED %s: GPIO%d is not a digital output line", l, ch.Port)
		}
		out.Leds[l] = ch
	}
	usedBy := map[int]LedOutput{}
	for _, l := range allLeds {
		ch := out.Leds[l]
		if !ch.Enabled {
			continue
		}
		if other, dup := usedBy[ch.Port]; dup {
			return base, fmt.Errorf("LEDs %s and %s are both assigned to %s - each LED needs its own output", other, l, digitalOutputLabel(ch.Port))
		}
		usedBy[ch.Port] = l
	}
	return out, nil
}

func digitalOutputLabel(port int) string {
	for _, c := range digitalOutputConnectors {
		if c.Port == port {
			return c.Label
		}
	}
	return fmt.Sprintf("GPIO%d", port)
}

func digitalInputModuleToDTO(c DigitalInputModuleConfig) DigitalInputModuleConfigDTO {
	dto := DigitalInputModuleConfigDTO{Chip: c.Chip, LiveEnabled: c.LiveEnabled}
	for _, ch := range c.Channels {
		assigned := ""
		if ch.Enabled {
			assigned = ch.Assigned.String()
		}
		dto.Channels = append(dto.Channels, DigitalInputChannelConfigDTO{
			Enabled: ch.Enabled, Assigned: assigned, Port: ch.Port, Inverted: ch.Inverted,
		})
	}
	return dto
}

func flowModuleToDTO(c FlowModuleConfig) FlowModuleConfigDTO {
	return FlowModuleConfigDTO{
		SensorType:   string(c.SensorType),
		Port:         c.Port,
		BaudRate:     c.BaudRate,
		UseRS485:     c.UseRS485,
		Address:      c.Address,
		Unit:         c.Unit,
		PollPeriodMs: int(c.PollPeriod / time.Millisecond),
	}
}

// ToDTO converts the internal Config into the editable shape the admin
// screen works with.
func ToDTO(c Config) ConfigDTO {
	return ConfigDTO{
		SystemName:                  c.SystemName,
		Language:                    c.Language,
		MassMeasurementEnabled:      c.MassMeasurementEnabled,
		Nozzles:                     NozzleConfigDTO{Has700Bar: &c.Nozzles.Has700Bar, SensorsEnabled: c.Nozzles.SensorsEnabled},
		PollPeriodMs:                int(c.PollPeriod / time.Millisecond),
		Stage1:                      stageToDTO(c.Stage1),
		Stage2:                      stageToDTO(c.Stage2),
		Homing:                      HomingConfigDTO{DurationMs: int(c.Homing.Duration / time.Millisecond)},
		PressureBlankTimeMs:         int(c.PressureBlankTime / time.Millisecond),
		OutputPressureFilterSamples: c.OutputPressureFilterSamples,
		Safety:                      safetyToDTO(c.Safety),
		Tank: TankConfigDTO{
			VolumeLitres:       c.Tank.VolumeLitres,
			NominalPressureBar: c.Tank.NominalPressureBar,
			NominalTempC:       c.Tank.NominalTempC,
		},
		Vent: ventToDTO(c.Vent),
		FinalVent: &FinalVentConfigDTO{
			IdlePeriodSec:       int(c.FinalVent.IdlePeriod / time.Second),
			RepressuriseTimeMs:  func() *int { n := int(c.FinalVent.RepressuriseTime / time.Millisecond); return &n }(),
			MainVentPressureBar: c.FinalVent.MainVentPressureBar,
			IdlePressureBar:     c.FinalVent.IdlePressureBar,
		},
		VentFan:            VentFanConfigDTO{OffDelayMs: int(c.VentFan.OffDelay / time.Millisecond)},
		CoolingFan:         CoolingFanConfigDTO{SetpointC: c.CoolingFan.SetpointC},
		CanModule:          canModuleToDTO(c.CanModule),
		TempModule:         tempModuleToDTO(c.TempModule),
		RelayModule:        relayModuleToDTO(c.RelayModule),
		DigitalInputModule: digitalInputModuleToDTO(c.DigitalInputModule),
		LedModule:          ledModuleToDTO(c.LedModule),
		FlowModule:         flowModuleToDTO(c.FlowModule),
	}
}

// applyStage merges an editable DTO onto an existing StageConfig,
// preserving the existing wiring (relay/sensor assignments, name).
func applyStage(base StageConfig, dto StageConfigDTO) StageConfig {
	base.MinStrokeTime = time.Duration(dto.MinStrokeTimeMs) * time.Millisecond
	base.MaxStrokeTime = time.Duration(dto.MaxStrokeTimeMs) * time.Millisecond
	base.SpikeDeltaBar = dto.SpikeDeltaBar
	base.SpikeWindow = time.Duration(dto.SpikeWindowMs) * time.Millisecond
	base.ReverseDelay = time.Duration(dto.ReverseDelayMs) * time.Millisecond
	base.PressureFilterSamples = dto.PressureFilterSamples
	return base
}

func validateStageDTO(label string, s StageConfigDTO) error {
	if s.MinStrokeTimeMs < 0 {
		return fmt.Errorf("%s: min stroke time cannot be negative", label)
	}
	if s.MaxStrokeTimeMs <= s.MinStrokeTimeMs {
		return fmt.Errorf("%s: max stroke time must be greater than min stroke time", label)
	}
	if s.SpikeDeltaBar <= 0 {
		return fmt.Errorf("%s: spike delta must be greater than zero", label)
	}
	if s.SpikeWindowMs <= 0 {
		return fmt.Errorf("%s: spike window must be greater than zero", label)
	}
	if s.ReverseDelayMs <= 0 {
		return fmt.Errorf("%s: reverse delay must be greater than zero", label)
	}
	if s.PressureFilterSamples < 1 {
		return fmt.Errorf("%s: pressure filter samples must be at least 1 (1 = disabled)", label)
	}
	return nil
}

// FromDTO merges an editable ConfigDTO onto an existing Config (keeping
// wiring/listen-address fields from base) and validates it. It does not
// mutate base; call LiveConfig.Set with the result.
func FromDTO(base Config, dto ConfigDTO) (Config, error) {
	if dto.PollPeriodMs < 10 {
		return base, fmt.Errorf("poll period must be at least 10ms")
	}
	if err := validateStageDTO("stage1", dto.Stage1); err != nil {
		return base, err
	}
	if err := validateStageDTO("stage2", dto.Stage2); err != nil {
		return base, err
	}
	safetyCfg, err := safetyFromDTO(base.Safety, dto.Safety)
	if err != nil {
		return base, err
	}
	if dto.Tank.VolumeLitres <= 0 {
		return base, fmt.Errorf("tank volume must be greater than zero")
	}
	ventCfg, err := ventFromDTO(base.Vent, dto.Vent)
	if err != nil {
		return base, err
	}
	if fv := dto.FinalVent; fv != nil {
		if fv.IdlePeriodSec < 0 {
			return base, fmt.Errorf("final vent idle period cannot be negative")
		}
		if r := fv.RepressuriseTimeMs; r != nil && *r < 0 {
			return base, fmt.Errorf("final vent repressurise time cannot be negative")
		}
		if fv.IdlePressureBar < 0 {
			return base, fmt.Errorf("idle pressure cannot be negative")
		}
		if fv.MainVentPressureBar <= fv.IdlePressureBar {
			return base, fmt.Errorf("main vent pressure must be above the idle pressure")
		}
	}
	if dto.VentFan.OffDelayMs < 0 {
		return base, fmt.Errorf("vent fan off delay cannot be negative")
	}
	if dto.Homing.DurationMs < 0 {
		return base, fmt.Errorf("homing duration cannot be negative")
	}
	if dto.PressureBlankTimeMs < 0 {
		return base, fmt.Errorf("pressure blank time cannot be negative")
	}
	if dto.OutputPressureFilterSamples < 1 {
		return base, fmt.Errorf("output pressure filter samples must be at least 1 (1 = disabled)")
	}

	out := base
	// A blank name is treated as "no change" rather than wiped to empty -
	// this is a cosmetic field, not something that should go missing from
	// a config file that predates it, or from a request that just forgot
	// to include it.
	if name := strings.TrimSpace(dto.SystemName); name != "" {
		out.SystemName = name
	}
	if lang := strings.TrimSpace(dto.Language); lang != "" {
		if !ValidLanguages[lang] {
			return base, fmt.Errorf("unsupported language %q", lang)
		}
		out.Language = lang
	}
	out.MassMeasurementEnabled = dto.MassMeasurementEnabled
	if dto.Nozzles.Has700Bar != nil {
		out.Nozzles.Has700Bar = *dto.Nozzles.Has700Bar
	}
	out.Nozzles.SensorsEnabled = dto.Nozzles.SensorsEnabled
	out.PollPeriod = time.Duration(dto.PollPeriodMs) * time.Millisecond
	out.Stage1 = applyStage(base.Stage1, dto.Stage1)
	out.Stage2 = applyStage(base.Stage2, dto.Stage2)
	out.Homing.Duration = time.Duration(dto.Homing.DurationMs) * time.Millisecond
	out.PressureBlankTime = time.Duration(dto.PressureBlankTimeMs) * time.Millisecond
	out.OutputPressureFilterSamples = dto.OutputPressureFilterSamples
	out.Safety = safetyCfg
	out.Tank.VolumeLitres = dto.Tank.VolumeLitres
	out.Tank.NominalPressureBar = dto.Tank.NominalPressureBar
	out.Tank.NominalTempC = dto.Tank.NominalTempC
	out.Vent = ventCfg
	if fv := dto.FinalVent; fv != nil {
		out.FinalVent = FinalVentConfig{
			IdlePeriod:          time.Duration(fv.IdlePeriodSec) * time.Second,
			RepressuriseTime:    base.FinalVent.RepressuriseTime,
			MainVentPressureBar: fv.MainVentPressureBar,
			IdlePressureBar:     fv.IdlePressureBar,
		}
		if r := fv.RepressuriseTimeMs; r != nil {
			out.FinalVent.RepressuriseTime = time.Duration(*r) * time.Millisecond
		}
	}
	out.VentFan.OffDelay = time.Duration(dto.VentFan.OffDelayMs) * time.Millisecond
	out.CoolingFan.SetpointC = dto.CoolingFan.SetpointC

	canCfg, err := canModuleFromDTO(base.CanModule, dto.CanModule)
	if err != nil {
		return base, err
	}
	out.CanModule = canCfg

	tempCfg, err := tempModuleFromDTO(base.TempModule, dto.TempModule)
	if err != nil {
		return base, err
	}
	out.TempModule = tempCfg

	relayCfg, err := relayModuleFromDTO(base.RelayModule, dto.RelayModule)
	if err != nil {
		return base, err
	}
	out.RelayModule = relayCfg

	digitalInputCfg, err := digitalInputModuleFromDTO(base.DigitalInputModule, dto.DigitalInputModule)
	if err != nil {
		return base, err
	}
	out.DigitalInputModule = digitalInputCfg

	ledCfg, err := ledModuleFromDTO(base.LedModule, dto.LedModule)
	if err != nil {
		return base, err
	}
	out.LedModule = ledCfg

	flowCfg, err := flowModuleFromDTO(base.FlowModule, dto.FlowModule)
	if err != nil {
		return base, err
	}
	out.FlowModule = flowCfg

	// The nozzle sensors must be wired before they can be relied on to
	// pick the nozzle - otherwise no fill could ever start.
	if out.Nozzles.SensorsEnabled {
		need := []DigitalInput{Nozzle350InUse}
		if out.Nozzles.Has700Bar {
			need = append(need, Nozzle700InUse)
		}
		for _, d := range need {
			assigned := false
			for _, ch := range out.DigitalInputModule.Channels {
				if ch.Enabled && ch.Assigned == d {
					assigned = true
				}
			}
			if !assigned {
				return base, fmt.Errorf("nozzle sensors are enabled, but %s is not assigned to an enabled digital input channel", d)
			}
		}
	}

	return out, nil
}

// flowModuleFromDTO validates and merges the flow sensor module's DTO
// onto the existing config. Port/BaudRate/Unit are only meaningful (and
// only validated) once a real sensor type is selected - with
// FlowSensorNone there's nothing to wire up yet, matching how the other
// modules don't validate channel wiring for a disabled channel either.
func flowModuleFromDTO(base FlowModuleConfig, dto FlowModuleConfigDTO) (FlowModuleConfig, error) {
	sensorType := FlowSensorType(dto.SensorType)
	if !ValidFlowSensorTypes[sensorType] {
		return base, fmt.Errorf("unknown flow sensor type %q", dto.SensorType)
	}
	if sensorType != FlowSensorNone {
		if strings.TrimSpace(dto.Port) == "" {
			return base, fmt.Errorf("flow sensor port cannot be empty")
		}
		if dto.BaudRate <= 0 {
			return base, fmt.Errorf("flow sensor baud rate must be greater than zero")
		}
		if dto.Address < 0 || dto.Address > 255 {
			return base, fmt.Errorf("flow sensor address must be 0-255")
		}
		if strings.TrimSpace(dto.Unit) == "" {
			return base, fmt.Errorf("flow sensor unit cannot be empty")
		}
		if dto.PollPeriodMs <= 0 {
			return base, fmt.Errorf("flow sensor poll period must be greater than zero")
		}
	}
	return FlowModuleConfig{
		SensorType: sensorType,
		Port:       strings.TrimSpace(dto.Port),
		BaudRate:   dto.BaudRate,
		UseRS485:   dto.UseRS485,
		Address:    dto.Address,
		Unit:       strings.TrimSpace(dto.Unit),
		PollPeriod: time.Duration(dto.PollPeriodMs) * time.Millisecond,
	}, nil
}

// canModuleFromDTO validates and merges the CAN pressure module's DTO
// onto the existing config. Kept separate from FromDTO above for
// readability, given how much channel-level validation there is.
func canModuleFromDTO(base CanModuleConfig, dto CanModuleConfigDTO) (CanModuleConfig, error) {
	if dto.Interface == "" {
		return base, fmt.Errorf("CAN interface name cannot be empty")
	}
	reqID, err := parseCanID(dto.RequestID)
	if err != nil {
		return base, err
	}
	respID, err := parseCanID(dto.ResponseID)
	if err != nil {
		return base, err
	}
	if dto.FunctionCode < 0 || dto.FunctionCode > 255 {
		return base, fmt.Errorf("CAN function code must be 0-255")
	}
	if dto.PollPeriodMs < 10 {
		return base, fmt.Errorf("CAN poll period must be at least 10ms")
	}
	if dto.ResponseTimeoutMs < 10 {
		return base, fmt.Errorf("CAN response timeout must be at least 10ms")
	}
	if len(dto.Channels) != CanChannelCount {
		return base, fmt.Errorf("CAN module must have exactly %d channels", CanChannelCount)
	}

	seen := map[SensorInput]bool{}
	var channels [CanChannelCount]CanChannelConfig
	for i, chDto := range dto.Channels {
		ch := CanChannelConfig{
			Enabled:    chDto.Enabled,
			CalLowRaw:  chDto.CalLowRaw,
			CalLowBar:  chDto.CalLowBar,
			CalHighRaw: chDto.CalHighRaw,
			CalHighBar: chDto.CalHighBar,
		}
		if chDto.Enabled {
			s, ok := ParseSensorInput(chDto.Assigned)
			if !ok || !isPressureSensor(s) {
				return base, fmt.Errorf("CAN channel %d: %q is not a valid pressure sensor assignment", i, chDto.Assigned)
			}
			if seen[s] {
				return base, fmt.Errorf("CAN channel %d: %s is already assigned to another enabled channel", i, s.String())
			}
			seen[s] = true
			ch.Assigned = s
			if chDto.CalLowRaw < 0 || chDto.CalLowRaw > 65535 || chDto.CalHighRaw < 0 || chDto.CalHighRaw > 65535 {
				return base, fmt.Errorf("CAN channel %d: calibration raw values must be 0-65535", i)
			}
			if chDto.CalHighRaw == chDto.CalLowRaw {
				return base, fmt.Errorf("CAN channel %d: high and low calibration raw values must differ", i)
			}
		}
		channels[i] = ch
	}

	return CanModuleConfig{
		Interface:       dto.Interface,
		RequestID:       reqID,
		ResponseID:      respID,
		FunctionCode:    byte(dto.FunctionCode),
		ChannelCount:    CanChannelCount,
		PollPeriod:      time.Duration(dto.PollPeriodMs) * time.Millisecond,
		ResponseTimeout: time.Duration(dto.ResponseTimeoutMs) * time.Millisecond,
		LiveEnabled:     dto.LiveEnabled,
		Channels:        channels,
	}, nil
}

// tempModuleFromDTO validates and merges the 1-Wire temperature module's
// DTO onto the existing config. A channel may be enabled with no
// DeviceID yet (not wired up) - it just won't produce readings until one
// is selected on the admin screen.
func tempModuleFromDTO(base TempModuleConfig, dto TempModuleConfigDTO) (TempModuleConfig, error) {
	if dto.PollPeriodMs < 1000 {
		return base, fmt.Errorf("temperature poll period must be at least 1000ms")
	}
	if len(dto.Channels) != TempChannelCount {
		return base, fmt.Errorf("temperature module must have exactly %d channels", TempChannelCount)
	}

	seen := map[SensorInput]bool{}
	seenDevice := map[string]int{} // DeviceID -> channel index
	var channels [TempChannelCount]TempChannelConfig
	for i, chDto := range dto.Channels {
		ch := TempChannelConfig{Enabled: chDto.Enabled, DeviceID: strings.TrimSpace(chDto.DeviceID)}
		if chDto.Enabled {
			s, ok := ParseSensorInput(chDto.Assigned)
			if !ok || !isTempSensor(s) {
				return base, fmt.Errorf("temperature channel %d: %q is not a valid temperature sensor assignment", i, chDto.Assigned)
			}
			if seen[s] {
				return base, fmt.Errorf("temperature channel %d: %s is already assigned to another enabled channel", i, s.String())
			}
			seen[s] = true
			ch.Assigned = s
			// One physical sensor can't stand in for two readings.
			if ch.DeviceID != "" {
				if j, dup := seenDevice[ch.DeviceID]; dup {
					return base, fmt.Errorf("temperature channels %d and %d both use 1-Wire device %s - each temperature needs its own sensor", j, i, ch.DeviceID)
				}
				seenDevice[ch.DeviceID] = i
			}
		}
		channels[i] = ch
	}

	return TempModuleConfig{
		PollPeriod:  time.Duration(dto.PollPeriodMs) * time.Millisecond,
		LiveEnabled: dto.LiveEnabled,
		Channels:    channels,
	}, nil
}

func ventToDTO(v VentConfig) VentConfigDTO {
	ms := func(d time.Duration) *int { n := int(d / time.Millisecond); return &n }
	bar := func(f float64) *float64 { return &f }
	return VentConfigDTO{
		OnTimeMs: ms(v.OnTime), OffTimeMs: ms(v.OffTime),
		SlowPressureBar: bar(v.SlowPressureBar), SlowOnTimeMs: ms(v.SlowOnTime), SlowOffTimeMs: ms(v.SlowOffTime),
		OpenPressureBar: bar(v.OpenPressureBar), EndPressureBar: bar(v.EndPressureBar),
		MaxTimeSec: func() *int { n := int(v.MaxTime / time.Second); return &n }(),
	}
}

// relayModuleFromDTO validates and merges the MCP23017 relay module's
// DTO onto the existing config. Rejects two enabled channels sharing a
// port or a valve up front - a wiring mistake here means the wrong
// physical valve fires, so it's worth catching before Apply rather than
// discovering it during a fill.
func relayModuleFromDTO(base RelayModuleConfig, dto RelayModuleConfigDTO) (RelayModuleConfig, error) {
	if strings.TrimSpace(dto.Chip) == "" {
		return base, fmt.Errorf("GPIO relay chip path cannot be empty")
	}
	if len(dto.Channels) > RelayChannelCount {
		return base, fmt.Errorf("relay module must have at most %d channels", RelayChannelCount)
	}
	// A config saved before the newer relays existed has fewer channels -
	// fill the missing slots from base (the defaults) where that slot's
	// valve and port aren't already taken by a saved channel, so an
	// upgrade picks up the new outputs instead of failing to load.
	if missing := RelayChannelCount - len(dto.Channels); missing > 0 {
		usedValve := map[string]bool{}
		usedPort := map[int]bool{}
		for _, ch := range dto.Channels {
			if ch.Enabled {
				usedValve[ch.Assigned] = true
				usedPort[ch.Port] = true
			}
		}
		padded := append([]RelayChannelConfigDTO{}, dto.Channels...)
		for i := len(dto.Channels); i < RelayChannelCount; i++ {
			b := base.Channels[i]
			ch := RelayChannelConfigDTO{Port: b.Port}
			if b.Enabled && !usedValve[b.Assigned.String()] && !usedPort[b.Port] {
				ch.Enabled = true
				ch.Assigned = b.Assigned.String()
				usedValve[ch.Assigned] = true
				usedPort[b.Port] = true
			}
			padded = append(padded, ch)
		}
		dto.Channels = padded
	}

	seenValve := map[RelayOutput]bool{}
	seenPort := map[int]bool{}
	var channels [RelayChannelCount]RelayChannelConfig
	for i, chDto := range dto.Channels {
		ch := RelayChannelConfig{Enabled: chDto.Enabled, Port: chDto.Port}
		if chDto.Enabled {
			r, ok := ParseRelayOutput(chDto.Assigned)
			if !ok {
				return base, fmt.Errorf("relay channel %d: %q is not a valid valve assignment", i, chDto.Assigned)
			}
			if seenValve[r] {
				return base, fmt.Errorf("relay channel %d: %s is already assigned to another enabled channel", i, r.String())
			}
			seenValve[r] = true
			if chDto.Port < 0 || chDto.Port > 15 {
				return base, fmt.Errorf("relay channel %d: port must be 0-15", i)
			}
			if seenPort[chDto.Port] {
				return base, fmt.Errorf("relay channel %d: port %d is already used by another enabled channel", i, chDto.Port)
			}
			seenPort[chDto.Port] = true
			ch.Assigned = r
		}
		channels[i] = ch
	}

	return RelayModuleConfig{
		Chip:        strings.TrimSpace(dto.Chip),
		LiveEnabled: dto.LiveEnabled,
		Channels:    channels,
	}, nil
}

// digitalInputConnectors is the hardware-constrained set of gpiochip0
// line numbers these digital inputs may be wired to - unlike the relay
// outputs' free 0-15 range, only these lines are usable on this board -
// each paired with the silkscreened connector label operators actually
// see on the board (the admin screen shows the label, not the raw GPIO
// line number). Input-5 has no entry - its line isn't wired out here.
var digitalInputConnectors = []struct {
	Port  int
	Label string
}{
	{2, "Input-1"},
	{3, "Input-2"},
	{5, "Input-3"},
	{6, "Input-4"},
	{12, "Input-6"},
	{13, "Input-7"},
	{16, "Input-8"},
}

var validDigitalInputPorts = func() map[int]bool {
	m := make(map[int]bool, len(digitalInputConnectors))
	for _, c := range digitalInputConnectors {
		m[c.Port] = true
	}
	return m
}()

// mayShareDigitalInputPort reports whether two signals may be wired to
// the same input connector. Only the two motor over-current contacts
// may: the current board has fewer inputs than signals, so both are
// wired in series to one connector and either tripping stops the
// booster. Any other shared connector is a wiring mistake.
func mayShareDigitalInputPort(a, b DigitalInput) bool {
	isOverCurrent := func(d DigitalInput) bool { return d == Motor1OverCurrent || d == Motor2OverCurrent }
	return isOverCurrent(a) && isOverCurrent(b)
}

// digitalInputModuleFromDTO validates and merges the digital input
// module's DTO onto the existing config, mirroring relayModuleFromDTO's
// shape - duplicate assignment/port checks, plus the allowed-line-number
// restriction relay ports don't have.
func digitalInputModuleFromDTO(base DigitalInputModuleConfig, dto DigitalInputModuleConfigDTO) (DigitalInputModuleConfig, error) {
	if strings.TrimSpace(dto.Chip) == "" {
		return base, fmt.Errorf("GPIO digital input chip path cannot be empty")
	}
	// A config file saved before a signal was added (e.g.
	// HydrogenDetected) has fewer channels - accept it and leave the
	// missing slots disabled, rather than failing the whole load and
	// silently falling back to built-in defaults for every setting.
	if len(dto.Channels) > DigitalInputChannelCount {
		return base, fmt.Errorf("digital input module must have at most %d channels", DigitalInputChannelCount)
	}

	seenSignal := map[DigitalInput]bool{}
	seenPort := map[int]DigitalInputChannelConfig{}
	var channels [DigitalInputChannelCount]DigitalInputChannelConfig
	for i, chDto := range dto.Channels {
		ch := DigitalInputChannelConfig{Enabled: chDto.Enabled, Port: chDto.Port, Inverted: chDto.Inverted}
		if chDto.Enabled {
			d, ok := ParseDigitalInput(chDto.Assigned)
			if !ok {
				return base, fmt.Errorf("digital input channel %d: %q is not a valid signal assignment", i, chDto.Assigned)
			}
			if seenSignal[d] {
				return base, fmt.Errorf("digital input channel %d: %s is already assigned to another enabled channel", i, d.String())
			}
			seenSignal[d] = true
			if !validDigitalInputPorts[chDto.Port] {
				return base, fmt.Errorf("digital input channel %d: %d is not one of the available input connectors (Input-1, Input-2, Input-3, Input-4, Input-6, Input-7, Input-8)", i, chDto.Port)
			}
			if other, used := seenPort[chDto.Port]; used {
				if !mayShareDigitalInputPort(other.Assigned, d) {
					return base, fmt.Errorf("digital input channel %d: port %d is already used by another enabled channel", i, chDto.Port)
				}
				if other.Inverted != chDto.Inverted {
					return base, fmt.Errorf("digital input channel %d: %s shares port %d with %s, so it must have the same polarity", i, d, chDto.Port, other.Assigned)
				}
			}
			ch.Assigned = d
			seenPort[chDto.Port] = ch
		}
		channels[i] = ch
	}

	return DigitalInputModuleConfig{
		Chip:        strings.TrimSpace(dto.Chip),
		LiveEnabled: dto.LiveEnabled,
		Channels:    channels,
	}, nil
}
