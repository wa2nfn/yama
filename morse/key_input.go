package morse

import (
	"strings"
	"yama/config"

	"go.bug.st/serial"
)

// KeyInput abstracts any physical keying source (DB9 Serial, VBand USB, etc.).
type KeyInput interface {
	ReadState() (dit bool, dah bool, err error)
	Close() error
}

// SerialKeyInput reads dit/dah states from a DB9 serial port's modem status lines.
type SerialKeyInput struct {
	Port           serial.Port
	DitPin         string
	DahPin         string
	IdleInputState bool
}

// NewSerialKeyInput configures power pins and pin mapping on an already-open serial port.
func NewSerialKeyInput(p serial.Port, pin1, powerPin, pin2 string, idleInputState bool, keyDevice string) *SerialKeyInput {
	useDTR := (powerPin == "DTR") || config.User.KeyParasiticPower
	useRTS := (powerPin == "RTS") || config.User.KeyParasiticPower
	_ = p.SetDTR(useDTR)
	_ = p.SetRTS(useRTS)

	ditPin := pin1
	dahPin := pin2
	if config.User.KeyerReversed && strings.ToLower(keyDevice) != "cootie" {
		ditPin = pin2
		dahPin = pin1
	}

	return &SerialKeyInput{
		Port:           p,
		DitPin:         ditPin,
		DahPin:         dahPin,
		IdleInputState: idleInputState,
	}
}

func (s *SerialKeyInput) ReadState() (bool, bool, error) {
	ms, err := s.Port.GetModemStatusBits()
	if err != nil {
		return false, false, err
	}
	dit := getModemPin(ms, s.DitPin) != s.IdleInputState
	dah := getModemPin(ms, s.DahPin) != s.IdleInputState
	return dit, dah, nil
}

func (s *SerialKeyInput) Close() error {
	if s.Port != nil {
		return s.Port.Close()
	}
	return nil
}

func getModemPin(ms *serial.ModemStatusBits, pin string) bool {
	switch pin {
	case "CD", "DCD":
		return ms.DCD
	case "DSR":
		return ms.DSR
	case "RI":
		return ms.RI
	case "CTS":
		fallthrough
	default:
		return ms.CTS
	}
}
