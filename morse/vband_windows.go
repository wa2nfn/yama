//go:build windows

package morse

import (
	"strings"
	"syscall"
	"yama/config"
)

var (
	user32           = syscall.NewLazyDLL("user32.dll")
	getAsyncKeyState = user32.NewProc("GetAsyncKeyState")
)

const (
	vkLControl = 0xA2 // VBand Dit (Tip)
	vkRControl = 0xA3 // VBand Dah (Ring)
)

// VBandKeyInput reads real-time Left/Right Ctrl states from a VBand USB adapter.
type VBandKeyInput struct {
	DitVK uintptr
	DahVK uintptr
}

func NewVBandKeyInput(keyDevice string) (*VBandKeyInput, error) {
	ditVK := uintptr(vkLControl)
	dahVK := uintptr(vkRControl)
	if config.User.KeyerReversed && strings.ToLower(keyDevice) != "cootie" {
		ditVK, dahVK = dahVK, ditVK
	}
	return &VBandKeyInput{
		DitVK: ditVK,
		DahVK: dahVK,
	}, nil
}

func (v *VBandKeyInput) ReadState() (bool, bool, error) {
	r1, _, _ := getAsyncKeyState.Call(v.DitVK)
	r2, _, _ := getAsyncKeyState.Call(v.DahVK)
	dit := (r1 & 0x8000) != 0
	dah := (r2 & 0x8000) != 0
	return dit, dah, nil
}

func (v *VBandKeyInput) Close() error {
	return nil
}
