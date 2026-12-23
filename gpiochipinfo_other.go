//go:build !linux

package main

import "fmt"

// ListGpioChips is only implemented on Linux (see gpiochipinfo_linux.go).
func ListGpioChips() ([]GpioChipInfo, error) {
	return nil, fmt.Errorf("GPIO chips can only be listed on Linux")
}
