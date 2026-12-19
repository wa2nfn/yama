//go:build linux

package morse

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"yama/config"
)

const (
	linuxEvKey        = 1
	linuxKeyLeftCtrl  = 29
	linuxKeyRightCtrl = 97
)

type linuxInputEvent struct {
	Sec   int64
	Usec  int64
	Type  uint16
	Code  uint16
	Value int32
}

var (
	linuxVBandMu    sync.Mutex
	linuxVBandFiles []*os.File
	linuxLeftDown   bool
	linuxRightDown  bool
)

func closeLinuxVBandFilesLocked() {
	for _, f := range linuxVBandFiles {
		_ = f.Close()
	}
	linuxVBandFiles = nil
	linuxLeftDown = false
	linuxRightDown = false
}

type VBandKeyInput struct {
	keyDevice string
}

func NewVBandKeyInput(keyDevice string) (*VBandKeyInput, error) {
	linuxVBandMu.Lock()
	defer linuxVBandMu.Unlock()

	closeLinuxVBandFilesLocked()

	matches, err := filepath.Glob("/dev/input/event*")
	if err != nil || len(matches) == 0 {
		return nil, fmt.Errorf("no Linux input devices found under /dev/input/event*")
	}

	var permDenied bool
	for _, path := range matches {
		f, openErr := os.Open(path)
		if openErr != nil {
			if os.IsPermission(openErr) {
				permDenied = true
			}
			continue
		}
		linuxVBandFiles = append(linuxVBandFiles, f)

		go func(dev *os.File) {
			var ev linuxInputEvent
			for {
				if err := binary.Read(dev, binary.LittleEndian, &ev); err != nil {
					return
				}
				if ev.Type != linuxEvKey {
					continue
				}
				if ev.Code == linuxKeyLeftCtrl {
					linuxVBandMu.Lock()
					linuxLeftDown = (ev.Value != 0)
					linuxVBandMu.Unlock()
				} else if ev.Code == linuxKeyRightCtrl {
					linuxVBandMu.Lock()
					linuxRightDown = (ev.Value != 0)
					linuxVBandMu.Unlock()
				}
			}
		}(f)
	}

	if len(linuxVBandFiles) == 0 {
		if permDenied {
			return nil, fmt.Errorf("VBand permission denied: run 'sudo usermod -aG input $USER' then log out and back in")
		}
		return nil, fmt.Errorf("unable to open any /dev/input/event* devices")
	}

	return &VBandKeyInput{keyDevice: keyDevice}, nil
}

func (v *VBandKeyInput) ReadState() (bool, bool, error) {
	linuxVBandMu.Lock()
	dit := linuxLeftDown
	dah := linuxRightDown
	linuxVBandMu.Unlock()

	if config.User.KeyerReversed && v.keyDevice != "Cootie" {
		dit, dah = dah, dit
	}
	return dit, dah, nil
}

func (v *VBandKeyInput) Close() error {
	linuxVBandMu.Lock()
	defer linuxVBandMu.Unlock()
	closeLinuxVBandFilesLocked()
	return nil
}
