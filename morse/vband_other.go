//go:build !windows && !linux && !darwin

package morse

import "fmt"

type VBandKeyInput struct{}

func NewVBandKeyInput(keyDevice string) (*VBandKeyInput, error) {
	return nil, fmt.Errorf("VBand is not supported on this OS (supported on Windows, Linux, and macOS)")
}

func (v *VBandKeyInput) ReadState() (bool, bool, error) {
	return false, false, fmt.Errorf("VBand not supported on this OS")
}

func (v *VBandKeyInput) Close() error {
	return nil
}
