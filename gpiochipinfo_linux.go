package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

// ListGpioChips reads the name, label and line count of every GPIO chip
// on the system, in chip number order, listing a chip with several
// /dev/gpiochipN paths once.
func ListGpioChips() ([]GpioChipInfo, error) {
	paths, err := filepath.Glob("/dev/gpiochip*")
	if err != nil {
		return nil, err
	}
	sort.Slice(paths, func(i, j int) bool { return gpioChipNumber(paths[i]) < gpioChipNumber(paths[j]) })

	var chips []GpioChipInfo
	for _, p := range paths {
		info, err := readGpioChipInfo(p)
		if err != nil {
			continue // not a GPIO chip we can read - leave it out
		}
		chips = append(chips, GpioChipInfo{
			Path:  p,
			Name:  cString(info.Name[:]),
			Label: cString(info.Label[:]),
			Lines: int(info.Lines),
		})
	}
	return dropGpioChipAliases(chips), nil
}

func gpioChipNumber(path string) int {
	n, err := strconv.Atoi(strings.TrimPrefix(filepath.Base(path), "gpiochip"))
	if err != nil {
		return 1 << 30
	}
	return n
}

func readGpioChipInfo(path string) (gpiochipInfo, error) {
	var info gpiochipInfo
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return info, err
	}
	defer syscall.Close(fd)
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), gpioGetChipInfoIoctl, uintptr(unsafe.Pointer(&info))); errno != 0 {
		return info, errno
	}
	return info, nil
}

// openGpioChip opens the chip a config value names (a label, or a
// device path - see resolveGpioChip) for line requests, returning its
// file descriptor and device path. A path that doesn't exist gets the
// list of chips that do appended to its error.
func openGpioChip(chip string) (fd int, path string, err error) {
	chips, listErr := ListGpioChips()
	if !isGpioChipPath(chip) {
		if listErr != nil {
			return -1, "", fmt.Errorf("list GPIO chips: %w", listErr)
		}
		if path, err = resolveGpioChip(chip, chips); err != nil {
			return -1, "", err
		}
	} else {
		path = chip
	}

	fd, err = syscall.Open(path, syscall.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, syscall.ENOENT) && listErr == nil {
			return -1, "", fmt.Errorf("open %s: %w (%s)", path, err, describeGpioChips(chips))
		}
		return -1, "", fmt.Errorf("open %s: %w", path, err)
	}
	return fd, path, nil
}
