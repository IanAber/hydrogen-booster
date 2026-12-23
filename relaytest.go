package main

import (
	"sort"
	"time"
)

// The relay test page (web/relays.html) lets an operator actuate each of
// the relay expander's 16 outputs by hand, one hold-to-run button per
// port: the relay closes while the button is held and opens again when
// it is released. It is only available in manual mode (see
// SetManualMode), so the automatic sequencer can never be driving the
// same relays.
//
// A held relay is a dead-man hold: the page repeats its press every few
// hundred milliseconds while the button stays down, and tickRelayTest
// opens any relay whose press hasn't been repeated within
// relayTestHoldTimeout - so a closed browser, a dropped network link or
// a missed pointer-up can't leave a relay closed.

// relayTestHoldTimeout is how long a held relay stays closed without a
// repeated press from the page.
const relayTestHoldTimeout = time.Second

// RelayTestPort is one relay output's state, as served to the relay
// test page.
type RelayTestPort struct {
	Port     int    `json:"port"`
	Assigned string `json:"assigned,omitempty"` // valve name (see RelayOutput.String), empty for a spare port
	On       bool   `json:"on"`
	Held     bool   `json:"held"` // closed by the relay test page
	Error    string `json:"error,omitempty"`
}

// RelayTestStatus is the relay test page's view of every relay output.
type RelayTestStatus struct {
	ManualMode bool            `json:"manualMode"`
	Live       bool            `json:"live"` // driving the real relay module, not the simulator
	Ports      []RelayTestPort `json:"ports"`
}

// RelayTestSet closes (on=true) or opens (on=false) one relay output
// from the relay test page, by expander port number (0-15).
//
// A press (on=true) needs manual mode. The first press of a port closes
// its relay; repeats while it's held only extend the dead-man deadline,
// and never re-close a relay something else (such as an emergency stop)
// has opened in the meantime. Closing a pump motor's relay is refused
// while faulted or while a sensor is not ready, as on the manual page.
//
// A release (on=false) opens the relay only if the relay test page is
// holding it, so a stray release never touches a relay the controller
// is driving itself.
func (c *Controller) RelayTestSet(port int, on bool) error {
	return c.relayTestSetAt(port, on, time.Now())
}

func (c *Controller) relayTestSetAt(port int, on bool, now time.Time) error {
	if port < 0 || port >= RelayPortCount {
		return msgErr("relay_port_invalid", map[string]any{"port": port}, "relay port %d is out of range 0-%d", port, RelayPortCount-1)
	}

	if !on {
		c.mu.Lock()
		_, held := c.relayTestHeld[port]
		delete(c.relayTestHeld, port)
		c.mu.Unlock()
		if !held {
			return nil
		}
		return c.setRelayPort(port, false)
	}

	if !c.ManualMode() {
		return msgErr("manual_not_enabled", nil, "manual control is not enabled")
	}

	c.mu.Lock()
	if _, held := c.relayTestHeld[port]; held {
		c.relayTestHeld[port] = now.Add(relayTestHoldTimeout)
		c.mu.Unlock()
		return nil
	}
	c.mu.Unlock()

	if r, ok := relayAssignedToPort(c.live.Snapshot().RelayModule, port); ok && (r == Pump1 || r == Pump2) {
		if err := c.pumpStartAllowed(); err != nil {
			return err
		}
	}
	if r, ok := relayAssignedToPort(c.live.Snapshot().RelayModule, port); ok && c.gate.reliefBlocked(r) {
		return msgErr("relief_needs_pump", map[string]any{"port": port}, "relay port %d is a relief valve, which only energises while its pump is running", port)
	}
	if err := c.setRelayPort(port, true); err != nil {
		return err
	}

	c.mu.Lock()
	if c.relayTestHeld == nil {
		c.relayTestHeld = map[int]time.Time{}
	}
	c.relayTestHeld[port] = now.Add(relayTestHoldTimeout)
	c.mu.Unlock()
	return nil
}

// tickRelayTest opens every held relay whose press hasn't been repeated
// within relayTestHoldTimeout, and every held relay once manual mode is
// off - called once per control-loop tick from Run().
func (c *Controller) tickRelayTest(now time.Time) {
	c.mu.Lock()
	manual := c.manualMode
	var expired []int
	for port, deadline := range c.relayTestHeld {
		if !manual || !now.Before(deadline) {
			expired = append(expired, port)
			delete(c.relayTestHeld, port)
		}
	}
	c.mu.Unlock()
	sort.Ints(expired)
	for _, port := range expired {
		_ = c.setRelayPort(port, false)
	}
}

// releaseRelayTest opens every relay the relay test page is holding.
func (c *Controller) releaseRelayTest() {
	c.mu.Lock()
	ports := make([]int, 0, len(c.relayTestHeld))
	for port := range c.relayTestHeld {
		ports = append(ports, port)
	}
	c.relayTestHeld = nil
	c.mu.Unlock()
	sort.Ints(ports)
	for _, port := range ports {
		_ = c.setRelayPort(port, false)
	}
}

// relayTestHolding reports whether the relay test page is holding r's
// relay closed - tickFans leaves such a relay alone.
func (c *Controller) relayTestHolding(r RelayOutput) bool {
	port, ok := relayPort(c.live.Snapshot().RelayModule, r)
	if !ok {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, held := c.relayTestHeld[port]
	return held
}

// RelayTestStatus reports every relay output's state for the relay
// test page.
func (c *Controller) RelayTestStatus() RelayTestStatus {
	cfg := c.live.Snapshot().RelayModule
	c.mu.Lock()
	st := RelayTestStatus{ManualMode: c.manualMode, Live: cfg.LiveEnabled}
	held := make(map[int]bool, len(c.relayTestHeld))
	for port := range c.relayTestHeld {
		held[port] = true
	}
	c.mu.Unlock()

	for port := 0; port < RelayPortCount; port++ {
		p := RelayTestPort{Port: port, Held: held[port]}
		if r, ok := relayAssignedToPort(cfg, port); ok {
			p.Assigned = r.String()
		}
		on, err := c.relayPortState(port)
		if err != nil {
			p.Error = err.Error()
		}
		p.On = on
		st.Ports = append(st.Ports, p)
	}
	return st
}

// setRelayPort drives one relay output by port: through its valve when
// one is assigned, so every reader of that valve sees the change, or
// directly (RelayPortIO) for a spare port.
func (c *Controller) setRelayPort(port int, on bool) error {
	if r, ok := relayAssignedToPort(c.live.Snapshot().RelayModule, port); ok {
		return c.io.SetRelay(r, on)
	}
	pio, ok := c.raw.(RelayPortIO)
	if !ok {
		return msgErr("relay_port_unavailable", map[string]any{"port": port}, "relay port %d has no valve assigned and can't be driven directly", port)
	}
	return pio.SetRelayPort(port, on)
}

// relayPortState is the read side of setRelayPort.
func (c *Controller) relayPortState(port int) (bool, error) {
	if r, ok := relayAssignedToPort(c.live.Snapshot().RelayModule, port); ok {
		return c.io.RelayState(r)
	}
	pio, ok := c.raw.(RelayPortIO)
	if !ok {
		return false, nil
	}
	return pio.RelayPortState(port)
}
