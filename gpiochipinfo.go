package main

import (
	"fmt"
	"path/filepath"
	"strings"
)

// GPIO chips are chosen in the config (RelayModuleConfig.Chip,
// DigitalInputModuleConfig.Chip, LedModuleConfig.Chip) by the chip's
// kernel label - e.g. "pinctrl-rp1" for the CM5's own GPIO or "mcp23017"
// for the relay expander - because the /dev/gpiochipN numbers aren't
// stable: they changed between kernel versions. A value starting with
// "/" is still taken as a device path, for setups that need one.

// GpioChipInfo describes one GPIO character device found on the system.
type GpioChipInfo struct {
	Path  string `json:"path"`  // e.g. "/dev/gpiochip0"
	Name  string `json:"name"`  // e.g. "gpiochip0"
	Label string `json:"label"` // e.g. "pinctrl-rp1"
	Lines int    `json:"lines"`
}

// dropGpioChipAliases keeps one entry per physical chip. Raspberry Pi OS
// adds /dev/gpiochip4 as an alias of /dev/gpiochip0 on some boards; the
// kernel reports the same unique chip name through either path. The path
// matching that name is preferred over an alias.
func dropGpioChipAliases(chips []GpioChipInfo) []GpioChipInfo {
	var out []GpioChipInfo
	index := map[string]int{}
	for _, c := range chips {
		i, seen := index[c.Name]
		if !seen {
			index[c.Name] = len(out)
			out = append(out, c)
		} else if filepath.Base(c.Path) == c.Name {
			out[i] = c
		}
	}
	return out
}

// isGpioChipPath reports whether a config chip value is a device path
// rather than a label.
func isGpioChipPath(chip string) bool {
	return strings.HasPrefix(chip, "/")
}

// resolveGpioChip turns a config chip value into a device path: a path
// is returned as is, a label is looked up in chips. Exactly one chip
// must carry the label.
func resolveGpioChip(chip string, chips []GpioChipInfo) (string, error) {
	if isGpioChipPath(chip) {
		return chip, nil
	}
	var found []GpioChipInfo
	for _, c := range chips {
		if c.Label == chip {
			found = append(found, c)
		}
	}
	switch len(found) {
	case 1:
		return found[0].Path, nil
	case 0:
		return "", fmt.Errorf("no GPIO chip labelled %q (%s)", chip, describeGpioChips(chips))
	default:
		paths := make([]string, len(found))
		for i, c := range found {
			paths[i] = c.Path
		}
		return "", fmt.Errorf("%d GPIO chips are labelled %q (%s) - use a device path instead", len(found), chip, strings.Join(paths, ", "))
	}
}

// describeGpioChips lists chips for an error message, so the journal
// shows which labels are actually available.
func describeGpioChips(chips []GpioChipInfo) string {
	if len(chips) == 0 {
		return "no GPIO chips found"
	}
	parts := make([]string, len(chips))
	for i, c := range chips {
		parts[i] = fmt.Sprintf("%s %q", c.Name, c.Label)
	}
	return "available: " + strings.Join(parts, ", ")
}
