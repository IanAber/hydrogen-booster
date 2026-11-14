package main

import "testing"

// Every relay, digital input connector and pressure input may serve
// only one function, and every function may use only one of them - the
// config is refused otherwise.
func TestDuplicateAssignmentsRejected(t *testing.T) {
	base := DefaultConfig()
	enabledRelays := func(d RelayModuleConfigDTO) []int {
		var idx []int
		for i, ch := range d.Channels {
			if ch.Enabled {
				idx = append(idx, i)
			}
		}
		return idx
	}

	t.Run("defaults are valid", func(t *testing.T) {
		if _, err := FromDTO(base, ToDTO(base)); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("relay port used twice", func(t *testing.T) {
		d := relayModuleToDTO(base.RelayModule)
		on := enabledRelays(d)
		d.Channels[on[1]].Port = d.Channels[on[0]].Port
		if _, err := relayModuleFromDTO(base.RelayModule, d); err == nil {
			t.Fatal("two functions on one relay should be refused")
		}
	})
	t.Run("relay function used twice", func(t *testing.T) {
		d := relayModuleToDTO(base.RelayModule)
		on := enabledRelays(d)
		d.Channels[on[1]].Assigned = d.Channels[on[0]].Assigned
		if _, err := relayModuleFromDTO(base.RelayModule, d); err == nil {
			t.Fatal("one function on two relays should be refused")
		}
	})
	t.Run("disabled relay rows don't count", func(t *testing.T) {
		d := relayModuleToDTO(base.RelayModule)
		on := enabledRelays(d)
		d.Channels[on[1]].Enabled = false
		d.Channels[on[1]].Port = d.Channels[on[0]].Port
		if _, err := relayModuleFromDTO(base.RelayModule, d); err != nil {
			t.Fatalf("a disabled row sharing a port should be allowed: %v", err)
		}
	})

	t.Run("digital input connector used twice", func(t *testing.T) {
		d := digitalInputModuleToDTO(base.DigitalInputModule)
		d.Channels[1].Enabled, d.Channels[0].Enabled = true, true
		d.Channels[1].Port = d.Channels[0].Port
		if _, err := digitalInputModuleFromDTO(base.DigitalInputModule, d); err == nil {
			t.Fatal("two signals on one input should be refused")
		}
	})
	t.Run("digital input signal used twice", func(t *testing.T) {
		d := digitalInputModuleToDTO(base.DigitalInputModule)
		d.Channels[1].Enabled, d.Channels[0].Enabled = true, true
		d.Channels[1].Assigned = d.Channels[0].Assigned
		if _, err := digitalInputModuleFromDTO(base.DigitalInputModule, d); err == nil {
			t.Fatal("one signal on two inputs should be refused")
		}
	})

	t.Run("pressure sensor on two inputs", func(t *testing.T) {
		d := canModuleToDTO(base.CanModule)
		d.Channels[1].Enabled, d.Channels[0].Enabled = true, true
		d.Channels[1].Assigned = d.Channels[0].Assigned
		if _, err := canModuleFromDTO(base.CanModule, d); err == nil {
			t.Fatal("one pressure reading from two CAN inputs should be refused")
		}
	})

	t.Run("LED output used twice", func(t *testing.T) {
		d := ledModuleToDTO(base.LedModule)
		d.Leds[1].Enabled, d.Leds[0].Enabled = true, true
		d.Leds[1].Port = d.Leds[0].Port
		if _, err := ledModuleFromDTO(base.LedModule, d); err == nil {
			t.Fatal("two LEDs on one output should be refused")
		}
	})
}

// The digital inputs and the LED digital outputs share gpiochip0, so
// their allowed lines must never overlap - otherwise an input and an
// output could be configured onto the same pin.
func TestDigitalInputAndOutputLinesDisjoint(t *testing.T) {
	for _, in := range digitalInputConnectors {
		if validDigitalOutputPorts[in.Port] {
			t.Errorf("GPIO line %d is both an input (%s) and an output", in.Port, in.Label)
		}
	}
}
