package morse

import (
	"fmt"
	"strings"
	"sync"
	"time"
	"yama/config"

	"go.bug.st/serial"
)

var IsManualOscModeActive bool
var txActive bool
var txLightMu sync.Mutex
var txLastHit time.Time

func RunManualOscillator(updateUI func(statusMsg, mainMsg string), enableTx bool) {
	IsManualOscModeActive = true

	defer func() {
		IsManualOscModeActive = false
	}()

	if config.User.KeyerPort == "" || config.User.KeyerPort == "None" {
		updateUI(
			" [red]No key device port selected.",
			"\n\n *** PRACTICE OSCILLATOR MODE ***\n\n ERROR: No key device port configured.\n\n Press ESC to exit this screen, THEN press Ctrl-K for KeyDevice to select a COM port or VBand.",
		)
		return
	}

	oscFreq := float64(config.User.Tone)
	osc, player := StartOscillator(oscFreq)
	if osc == nil || player == nil {
		updateUI(
			" [red]Audio Failure",
			"\n\n *** PRACTICE OSCILLATOR MODE ***\n\n CRITICAL FAIL - osc or player is nil!\n\n Press ESC to exit.",
		)
		return
	}

	player.SetVolume(0.0)

	// Parse which pin(s) the Transmitter Interface is allowed to toggle
	txIfc := strings.ToUpper(strings.TrimSpace(config.User.TransmitterInterface))
	txUseDTR := strings.HasPrefix(txIfc, "DTR") || txIfc == "BOTH"
	txUseRTS := strings.HasPrefix(txIfc, "RTS") || txIfc == "BOTH"
	if !txUseDTR && !txUseRTS {
		txUseDTR = true
	}

	// --- STRICT LOCAL STATE FOR RAPID F4 RESTARTS ---
	var mu sync.Mutex
	var localPort serial.Port
	var localInput KeyInput
	var txPort serial.Port

	setTxKey := func(down bool) {
		if txPort == nil {
			return
		}
		if txUseDTR {
			_ = txPort.SetDTR(down)
		}
		if txUseRTS {
			_ = txPort.SetRTS(down)
		}
		txLightMu.Lock()
		txActive = down
		if down {
			txLastHit = time.Now()
		}
		txLightMu.Unlock()
	}

	// Clean teardown of ports, input, and audio
	defer func() {
		if player != nil {
			player.SetVolume(0.0)
			time.Sleep(50 * time.Millisecond)
			player.Pause()
		}

		if txPort != nil {
			setTxKey(false)
		}

		mu.Lock()
		isShared := (txPort != nil && txPort == localPort)
		if txPort != nil && !isShared {
			txPort.Close()
		}
		if localPort != nil {
			localPort.Close()
		} else if localInput != nil {
			_ = localInput.Close()
		}
		mu.Unlock()
	}()

	mode := &serial.Mode{
		BaudRate: config.User.KeyerPortSpeed,
		Parity:   serial.NoParity,
		StopBits: serial.OneStopBit,
		DataBits: 8,
	}

	var monitorPin1, monitorPin2, powerPin string

	// ALWAYS parse the single 3-part configuration string
	pinParts := strings.Split(config.User.KeyLineWireMode, "-")
	if len(pinParts) > 0 {
		monitorPin1 = strings.Split(pinParts[0], ":")[0]
	}
	if len(pinParts) > 1 {
		powerPin = strings.Split(pinParts[1], ":")[0]
	}
	if len(pinParts) > 2 {
		monitorPin2 = strings.Split(pinParts[2], ":")[0]
	}

	idleInputState := config.User.KeyLineIdlePolarity

	// --- GLOBAL STATE FOR THE GOROUTINE ---
	var memDit, memDah, lastWasDit, ultimaticLastDit bool
	var realtimeDit, realtimeDah bool
	var elementStartTime time.Time
	var currentElementDur time.Duration
	var isPlaying bool

	// BULLETPROOF GOROUTINE CLEANUP
	stopPolling := make(chan struct{})
	defer close(stopPolling)

	// The Background Memory Goroutine (Spawned exactly ONCE)
	go func() {
		var prevDit, prevDah bool
		for {
			select {
			case <-stopPolling:
				return
			default:
				// STRICT LOCK: Prevents Torn Interface Panic during F4 toggles
				mu.Lock()
				in := localInput
				mu.Unlock()

				if in == nil {
					time.Sleep(10 * time.Millisecond)
					continue
				}

				currDit, currDah, err := in.ReadState()
				if err == nil {
					mu.Lock()
					realtimeDit = currDit
					realtimeDah = currDah

					// Edge detection for Ultimatic
					if currDit && !prevDit {
						ultimaticLastDit = true
					}
					if currDah && !prevDah {
						ultimaticLastDit = false
					}

					prevDit = currDit
					prevDah = currDah

					if isPlaying {
						elapsed := time.Since(elementStartTime).Seconds()
						// Avoid division by zero panic on init
						if currentElementDur.Seconds() > 0 {
							threshLimit := currentElementDur.Seconds() * config.User.DitDahThreshold
							if elapsed >= threshLimit {
								if currDit {
									memDit = true
								}
								if currDah {
									memDah = true
								}
							}
						}
					} else {
						if currDit {
							memDit = true
						}
						if currDah {
							memDah = true
						}
					}
					mu.Unlock()
				}
				time.Sleep(2 * time.Millisecond)
			}
		}
	}()

	for !IsStopping {
		// 1. Open Input (VBand or Serial Port)
		if config.User.KeyerPort == "VBand" {
                        vbIn, err := NewVBandKeyInput(config.User.KeyDevice)
                        if err != nil {
                                updateUI(
                                        " [red]VBand Error",
                                        fmt.Sprintf("\n\n *** PRACTICE OSCILLATOR MODE ***\n\n ERROR: %v\n\n Press ESC to exit.", err),
                                )
                                return
                        }
                        if dit, dah, rErr := vbIn.ReadState(); rErr == nil && (dit || dah) {
                                _ = vbIn.Close()
                                updateUI(
                                        " [red]VBand Key Stuck Down[-]",
                                        "\n\n *** PRACTICE OSCILLATOR MODE ***\n\n ERROR: VBand input is stuck keyed down on startup.\n\n If using a straight key, use a TRS (stereo) plug — NOT a mono TS plug\n (a TS plug shorts Right Ctrl to ground and blocks ESC in Windows).\n\n Unplug the key, tap Left/Right Ctrl if needed, then press ESC to exit.",
                                )
                                return
                        }
                        mu.Lock()
                        localPort = nil
                        localInput = vbIn
                        mu.Unlock()
		} else {
			for !IsStopping {
				mu.Lock()
				if localPort != nil {
					localPort.Close()
					localPort = nil
				}
				localInput = nil
				mu.Unlock()

				newPort, openErr := serial.Open(config.User.KeyerPort, mode)
				if openErr != nil {
					updateUI(
						" [yellow]Waiting for key device...",
						fmt.Sprintf("\n\n *** MANUAL OSCILLATOR MODE ***\n\n Waiting for port: %s\n\n Insert your key device and send, or press ESC to exit.", config.User.KeyerPort),
					)
					time.Sleep(1 * time.Second)
					continue
				}

				serialIn := NewSerialKeyInput(newPort, monitorPin1, powerPin, monitorPin2, idleInputState, config.User.KeyDevice)

				// Safely assign back to local port & input
				mu.Lock()
				localPort = newPort
				localInput = serialIn
				ActiveEchoPort = newPort // Kept to satisfy global dependencies, but safely overwritten
				mu.Unlock()

				time.Sleep(500 * time.Millisecond)
				break
			}
		}

		// 2. Open Transmitter Port (if enabled)
		if enableTx && config.User.TransmitterPort != "" && config.User.TransmitterPort != "None" {
			if localPort != nil && strings.EqualFold(config.User.TransmitterPort, config.User.KeyerPort) {
				txPort = localPort
			} else {
				txPort, _ = serial.Open(config.User.TransmitterPort, mode)
			}

			// Only lower the configured TX pin(s) so we never kill the Key Device power pin on a shared port
			if txPort != nil {
				setTxKey(false)
			}
		}

		if IsStopping {
			break
		}

		// Build the status messages based strictly on the user's intent
		if enableTx {
			if txPort != nil {
				// Do not overwrite the scary warning, so pass empty strings
				updateUI("", "")
			} else {
				updateUI(" [red]WARNING: TX Port failed to open! TX Disabled.[-]", "")
			}
		} else {
			updateUI(
				"",
				fmt.Sprintf("\n\n *** PRACTICE OSCILLATOR MODE ***\n\n Connected to input %s.\n\n Freely key now...\n\nor press ESC to exit.", config.User.KeyerPort),
			)
		}

		// --- TX HANG-LIGHT GOROUTINE ---
		if enableTx && txPort != nil {
			// Force the initial "STANDBY" state to paint immediately
			updateUI(" [white]STANDBY[-] LIVE ON AIR", "")

			go func() {
				isLit := false
				for !IsStopping {
					txLightMu.Lock()
					active := txActive
					last := txLastHit
					txLightMu.Unlock()

					// 180ms hang time keeps the light solid between fast dits/dahs
					shouldBeLit := active || time.Since(last) < 180*time.Millisecond

					if shouldBeLit && !isLit {
						isLit = true
						updateUI(" [red:white:b] \u2588 TX \u2588 [-:-:-] LIVE ON AIR", "")
					} else if !shouldBeLit && isLit {
						isLit = false
						updateUI(" [white]STANDBY[-] LIVE ON AIR", "")
					}
					time.Sleep(20 * time.Millisecond) // 50 FPS refresh
				}
			}()
		}

		// Unified Element Player (Handles Audio + Tx Keying)
		playPerfectElement := func(duration, gap time.Duration) {
			mu.Lock()
			isPlaying = true
			elementStartTime = time.Now()
			currentElementDur = duration
			mu.Unlock()

			setTxKey(true)
			player.SetVolume(1.0)

			time.Sleep(duration)

			mu.Lock()
			isPlaying = false
			mu.Unlock()

			setTxKey(false)
			player.SetVolume(0.0)
			time.Sleep(gap)
		}

		var wasDown bool

		for !IsStopping {
			mu.Lock()
			rdit, rdah := realtimeDit, realtimeDah
			mdit, mdah := memDit, memDah
			uLastDit := ultimaticLastDit
			memDit, memDah = false, false

			in := localInput // Strictly locked local read
			mu.Unlock()

			// Disconnect safety check
			if in == nil {
				time.Sleep(10 * time.Millisecond)
				continue
			}

			_, _, err := in.ReadState()
			if err != nil {
				setTxKey(false)
				player.SetVolume(0.0)
				wasDown = false
				updateUI(
					" [red]Device disconnected...",
					"\n\n *** MANUAL OSCILLATOR MODE ***\n\n Connection lost.\n\n Reinsert your key device, or press ESC to exit.",
				)
				time.Sleep(500 * time.Millisecond)
				break
			}

			// --- DEVICE LOGIC ---
			dev := strings.ToLower(config.User.KeyDevice)
			isContinuousTone := (dev == "cootie" || dev == "key/bug" || strings.Contains(dev, "straight") || dev == "bug" || dev == "key")

			if isContinuousTone {
				// True Continuous Audio Tone (Raw lines, no forced elements)
				keyDown := rdit
				if dev == "cootie" {
					keyDown = rdit || rdah
				}

				if keyDown && !wasDown {
					setTxKey(true)
					player.SetVolume(1.0)
					wasDown = true
				} else if !keyDown && wasDown {
					setTxKey(false)
					player.SetVolume(0.0)
					wasDown = false
				}
			} else {
				// PADDLES (Iambic A, Iambic B, Ultimatic)
				playElement, nextLastWasDit := EvaluatePaddleAction(config.User.KeyDevice, rdit, rdah, mdit, mdah, lastWasDit, uLastDit)

				if playElement == 1 || playElement == 2 {
					tp := GetTiming(false, config.User)
					gap := time.Duration(tp.InterElement * float64(time.Second))
					if playElement == 1 {
						playPerfectElement(time.Duration(tp.DitDuration*float64(time.Second)), gap)
					} else {
						playPerfectElement(time.Duration(tp.DahDuration*float64(time.Second)), gap)
					}
					lastWasDit = nextLastWasDit
				}
			}

			time.Sleep(1 * time.Millisecond)
		}
	}

	updateUI("STOP", "")
}
