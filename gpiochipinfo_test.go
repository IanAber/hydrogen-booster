package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var testGpioChips = []GpioChipInfo{
	{Path: "/dev/gpiochip0", Name: "gpiochip0", Label: "pinctrl-rp1", Lines: 54},
	{Path: "/dev/gpiochip10", Name: "gpiochip10", Label: "gpio-brcmstb@107d508500", Lines: 32},
	{Path: "/dev/gpiochip13", Name: "gpiochip13", Label: "mcp23017", Lines: 16},
}

func TestResolveGpioChipByLabel(t *testing.T) {
	path, err := resolveGpioChip("mcp23017", testGpioChips)
	if err != nil || path != "/dev/gpiochip13" {
		t.Fatalf("resolve mcp23017 = %q, %v; want /dev/gpiochip13", path, err)
	}
	path, err = resolveGpioChip("pinctrl-rp1", testGpioChips)
	if err != nil || path != "/dev/gpiochip0" {
		t.Fatalf("resolve pinctrl-rp1 = %q, %v; want /dev/gpiochip0", path, err)
	}
}

func TestResolveGpioChipPathPassesThrough(t *testing.T) {
	path, err := resolveGpioChip("/dev/gpiochip99", testGpioChips)
	if err != nil || path != "/dev/gpiochip99" {
		t.Fatalf("resolve path = %q, %v; want it unchanged", path, err)
	}
}

func TestResolveGpioChipUnknownLabelListsChips(t *testing.T) {
	_, err := resolveGpioChip("pinctrl-bcm2711", testGpioChips)
	if err == nil {
		t.Fatal("expected an error for a label no chip has")
	}
	for _, want := range []string{"pinctrl-bcm2711", `gpiochip0 "pinctrl-rp1"`, `gpiochip13 "mcp23017"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q should mention %s", err, want)
		}
	}
}

func TestResolveGpioChipAmbiguousLabel(t *testing.T) {
	chips := append([]GpioChipInfo{}, testGpioChips...)
	chips = append(chips, GpioChipInfo{Path: "/dev/gpiochip14", Name: "gpiochip14", Label: "mcp23017", Lines: 16})
	if _, err := resolveGpioChip("mcp23017", chips); err == nil {
		t.Fatal("expected an error when two chips share the label")
	}
}

func TestGpioChipAliasIsNotAmbiguous(t *testing.T) {
	real := GpioChipInfo{Path: "/dev/gpiochip0", Name: "gpiochip0", Label: "pinctrl-rp1", Lines: 54}
	alias := real
	alias.Path = "/dev/gpiochip4"
	for _, chips := range [][]GpioChipInfo{{real, alias}, {alias, real}} {
		got := dropGpioChipAliases(chips)
		if len(got) != 1 {
			t.Fatalf("chips = %v, want one entry", got)
		}
		if path, err := resolveGpioChip("pinctrl-rp1", got); err != nil || path != "/dev/gpiochip0" {
			t.Errorf("resolve = %q, %v; want /dev/gpiochip0", path, err)
		}
	}

	// Two real chips sharing a label stay separate, and so ambiguous.
	other := GpioChipInfo{Path: "/dev/gpiochip4", Name: "gpiochip4", Label: "pinctrl-rp1", Lines: 54}
	if _, err := resolveGpioChip("pinctrl-rp1", dropGpioChipAliases([]GpioChipInfo{real, other})); err == nil {
		t.Error("expected an error when two real chips share the label")
	}
}

func TestLoadConfigFileMigratesOldDefaultChipPaths(t *testing.T) {
	cfg := DefaultConfig()
	cfg.RelayModule.Chip = "/dev/gpiochip16"
	cfg.DigitalInputModule.Chip = "/dev/gpiochip0"
	cfg.LedModule.Chip = "/dev/gpiochip7" // not an old default: a deliberate choice, kept

	path := filepath.Join(t.TempDir(), "config.json")
	if err := SaveConfigFile(path, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, ok, err := LoadConfigFile(path, DefaultConfig())
	if err != nil || !ok {
		t.Fatalf("load: ok=%v err=%v", ok, err)
	}
	if loaded.RelayModule.Chip != RelayChipLabel {
		t.Errorf("relay chip = %q, want %q", loaded.RelayModule.Chip, RelayChipLabel)
	}
	if loaded.DigitalInputModule.Chip != SocGpioChipLabel {
		t.Errorf("digital input chip = %q, want %q", loaded.DigitalInputModule.Chip, SocGpioChipLabel)
	}
	if loaded.LedModule.Chip != "/dev/gpiochip7" {
		t.Errorf("LED chip = %q, want the deliberate path kept", loaded.LedModule.Chip)
	}
}

func TestSeedConfigUsesChipLabels(t *testing.T) {
	data, err := os.ReadFile("config.json")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "/dev/gpiochip") {
		t.Error("config.json should name GPIO chips by label, not /dev/gpiochipN")
	}
}
