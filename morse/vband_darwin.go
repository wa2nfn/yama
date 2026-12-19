//go:build darwin

package morse

import (
	"fmt"
	"sync"
	"yama/config"

	"github.com/ebitengine/purego"
)

const (
	cgEventSourceStateCombinedSessionState int32  = 0
	macVKLeftControl                       uint16 = 0x3B
	macVKRightControl                      uint16 = 0x3E
)

var (
	macCGOnce          sync.Once
	macCGLoadErr       error
	cgEventSourceState func(stateID int32, key uint16) bool
)

func loadCoreGraphics() error {
	macCGOnce.Do(func() {
		cg, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			macCGLoadErr = fmt.Errorf("failed to load CoreGraphics: %w", err)
			return
		}
		purego.RegisterLibFunc(&cgEventSourceState, cg, "CGEventSourceKeyState")
	})
	return macCGLoadErr
}

type VBandKeyInput struct {
	keyDevice string
}

func NewVBandKeyInput(keyDevice string) (*VBandKeyInput, error) {
	if err := loadCoreGraphics(); err != nil {
		return nil, err
	}
	return &VBandKeyInput{keyDevice: keyDevice}, nil
}

func (v *VBandKeyInput) ReadState() (bool, bool, error) {
	if cgEventSourceState == nil {
		return false, false, fmt.Errorf("CoreGraphics not initialized")
	}
	dit := cgEventSourceState(cgEventSourceStateCombinedSessionState, macVKLeftControl)
	dah := cgEventSourceState(cgEventSourceStateCombinedSessionState, macVKRightControl)

	if config.User.KeyerReversed && v.keyDevice != "Cootie" {
		dit, dah = dah, dit
	}
	return dit, dah, nil
}

func (v *VBandKeyInput) Close() error {
	return nil
}
