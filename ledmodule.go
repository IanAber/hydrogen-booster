package main

import (
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
)

// LedOutput enumerates the status indicator LEDs on the digital output
// ports. Each one mirrors part of the delivery state (see
// Controller.tickLeds) - nothing else drives them.
type LedOutput int

const (
	LedH2Inlet    LedOutput = iota // follows the H2Input solenoid
	Led350Active                   // follows the H2Output350 solenoid
	Led700Active                   // follows the H2Output700 solenoid
	LedVentActive                  // on for the post-fill vent cycle, flashing 1 Hz during the final vent

	LedCount // not an LED - sizes LedModuleConfig.Leds
)

var allLeds = []LedOutput{LedH2Inlet, Led350Active, Led700Active, LedVentActive}

func (l LedOutput) String() string {
	switch l {
	case LedH2Inlet:
		return "LedH2Inlet"
	case Led350Active:
		return "Led350Active"
	case Led700Active:
		return "Led700Active"
	case LedVentActive:
		return "LedVentActive"
	default:
		return "unknown"
	}
}

// ParseLedOutput is the inverse of LedOutput.String().
func ParseLedOutput(s string) (LedOutput, bool) {
	for _, l := range allLeds {
		if l.String() == s {
			return l, true
		}
	}
	return 0, false
}

// digitalOutputConnectors is the set of gpiochip0 lines wired out to the
// board's digital output connectors, each with its silkscreened label -
// the LEDs may only be assigned to these.
var digitalOutputConnectors = []struct {
	Port  int
	Label string
}{
	{17, "Output 0"},
	{19, "Output 1"},
	{20, "Output 2"},
	{21, "Output 3"},
	{22, "Output 4"},
	{23, "Output 5"},
	{24, "Output 6"},
	{26, "Output 7"},
}

var validDigitalOutputPorts = func() map[int]bool {
	m := make(map[int]bool, len(digitalOutputConnectors))
	for _, c := range digitalOutputConnectors {
		m[c.Port] = true
	}
	return m
}()

// LedIO is an optional IO capability: driving the status LEDs.
// Controller type-asserts for it (like FlowMeterIO), so IO
// implementations without LEDs (e.g. test fakes) need nothing extra.
type LedIO interface {
	SetLed(l LedOutput, on bool) error
	LedState(l LedOutput) (bool, error)
}

// LedModule drives the status LEDs through the SoC's GPIO controller,
// the same way RelayModule drives the relay expander: while
// LedModule.LiveEnabled is on, an LED assigned to an output is driven on
// the real line; otherwise SetLed/LedState report unhandled and
// CompositeIO falls back to the simulator.
type LedModule struct {
	live   *LiveConfig
	openFn func(chipPath string, offsets []int, consumer string) (GpioLines, error)
	errLog errorLatch

	mu        sync.Mutex
	lines     GpioLines
	openSig   string
	portIndex map[LedOutput]int

	stop chan struct{}
}

func NewLedModule(live *LiveConfig, openFn func(chipPath string, offsets []int, consumer string) (GpioLines, error)) *LedModule {
	return &LedModule{live: live, openFn: openFn, stop: make(chan struct{})}
}

func ledConfigSignature(cfg LedModuleConfig) string {
	var b strings.Builder
	b.WriteString(cfg.Chip)
	for i, ch := range cfg.Leds {
		if ch.Enabled {
			fmt.Fprintf(&b, "|%s:%d", LedOutput(i), ch.Port)
		}
	}
	return b.String()
}

// Run opens or releases the line request as LiveEnabled/wiring changes;
// call it once in a goroutine.
func (m *LedModule) Run() {
	for {
		select {
		case <-m.stop:
			return
		default:
		}
		cfg := m.live.Snapshot().LedModule
		if !cfg.LiveEnabled {
			m.closeLines()
		} else if sig := ledConfigSignature(cfg); sig != m.currentSignature() {
			if err := m.openLines(cfg); err != nil {
				m.errLog.report("LED outputs", err)
				time.Sleep(1 * time.Second)
				continue
			}
			m.errLog.report("LED outputs", nil)
			log.Printf("LED outputs: live ON (%s)", cfg.Chip)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (m *LedModule) Stop() {
	close(m.stop)
	m.closeLines()
}

func (m *LedModule) currentSignature() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.openSig
}

func (m *LedModule) openLines(cfg LedModuleConfig) error {
	var offsets []int
	idx := map[LedOutput]int{}
	for i, ch := range cfg.Leds {
		if !ch.Enabled {
			continue
		}
		idx[LedOutput(i)] = len(offsets)
		offsets = append(offsets, ch.Port)
	}
	if len(offsets) == 0 {
		return fmt.Errorf("no LEDs assigned to an output")
	}

	// Release the old request first - the kernel won't grant a line this
	// handle still holds (see RelayModule.openLines).
	m.mu.Lock()
	old := m.lines
	m.lines = nil
	m.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}

	lines, err := m.openFn(cfg.Chip, offsets, "hydrogen-booster-leds")
	if err != nil {
		return fmt.Errorf("open %s: %w", cfg.Chip, err)
	}
	m.mu.Lock()
	m.lines = lines
	m.portIndex = idx
	m.openSig = ledConfigSignature(cfg)
	m.mu.Unlock()
	return nil
}

func (m *LedModule) closeLines() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lines != nil {
		_ = m.lines.Close()
		m.lines = nil
	}
	m.portIndex = nil
	m.openSig = ""
}

// SetLed drives l if it's assigned and the module is live; handled is
// false otherwise.
func (m *LedModule) SetLed(l LedOutput, on bool) (handled bool, err error) {
	m.mu.Lock()
	lines := m.lines
	idx, ok := m.portIndex[l]
	m.mu.Unlock()
	if lines == nil || !ok {
		return false, nil
	}
	bit := uint64(1) << uint(idx)
	bits := uint64(0)
	if on {
		bits = bit
	}
	return true, lines.SetValues(bit, bits)
}

// LedState reads l back if it's assigned and the module is live.
func (m *LedModule) LedState(l LedOutput) (on bool, handled bool, err error) {
	m.mu.Lock()
	lines := m.lines
	idx, ok := m.portIndex[l]
	m.mu.Unlock()
	if lines == nil || !ok {
		return false, false, nil
	}
	bits, err := lines.GetValues()
	if err != nil {
		return false, true, err
	}
	return bits&(uint64(1)<<uint(idx)) != 0, true, nil
}
