package morse

import (
	"log"
	"sort"
	"strings"
	"sync"
	"time"
	"yama/config"

	"go.bug.st/serial"
)

var ForceEchoRetry bool
var ForceEchoFinish bool
var ForceEchoRest bool
var AutoNextAction rune
var OnEchoReadyCursor func(visible bool)

type EchoStats struct {
	// Elements
	ShortDits, LongDits, PerfectDits int
	ShortDahs, LongDahs, PerfectDahs int

	// Spaces
	ShortElementGaps, LongElementGaps, PerfectElementGaps int
	ShortCharGaps, LongCharGaps, PerfectCharGaps          int
	ShortWordGaps, LongWordGaps, PerfectWordGaps          int

	// Duration sums for calculating Actual Average ms
	SumDitMs, SumDahMs                             float64
	SumElementGapsMs, SumCharGapsMs, SumWordGapsMs float64

	// Overall
	InvalidSymbols int
	Retries        int
	TotalChars     int
	TotalWords     int
}

type CharStat struct {
	Sent       int // Times YAMA expected this symbol
	Wrong      int // Decoded as a different valid Morse symbol
	Invalid    int // Decoded as '*' (non-Morse)
	TimingFlaw int // Decoded right, but had a short/long dit, dah, or intra-char gap
}

type CharStatRow struct {
	Sym        string
	Sent       int
	Wrong      int
	Invalid    int
	TimingFlaw int
	CleanPct   float64
}

var (
	charStatsMu      sync.Mutex
	SessionCharStats = make(map[string]*CharStat)
)

func ResetCharStats() {
	charStatsMu.Lock()
	defer charStatsMu.Unlock()
	SessionCharStats = make(map[string]*CharStat)
}

func recordCharStat(expectedSym string, isWrong bool, isInvalid bool, hasTimingFlaw bool) {
	if expectedSym == "" || expectedSym == " " {
		return
	}
	charStatsMu.Lock()
	defer charStatsMu.Unlock()

	st, ok := SessionCharStats[expectedSym]
	if !ok {
		st = &CharStat{}
		SessionCharStats[expectedSym] = st
	}
	st.Sent++
	if isInvalid {
		st.Invalid++
	} else if isWrong {
		st.Wrong++
	} else if hasTimingFlaw {
		st.TimingFlaw++
	}
}

// GetSortedCharStats returns a thread-safe snapshot sorted worst-first
// (highest Wrong+Invalid, then TimingFlaw, then alphabetical).
func GetSortedCharStats() []CharStatRow {
	charStatsMu.Lock()
	rows := make([]CharStatRow, 0, len(SessionCharStats))
	for sym, st := range SessionCharStats {
		cleanPct := 0.0
		if st.Sent > 0 {
			clean := st.Sent - (st.Wrong + st.Invalid + st.TimingFlaw)
			cleanPct = float64(clean) / float64(st.Sent) * 100.0
		}
		rows = append(rows, CharStatRow{
			Sym:        sym,
			Sent:       st.Sent,
			Wrong:      st.Wrong,
			Invalid:    st.Invalid,
			TimingFlaw: st.TimingFlaw,
			CleanPct:   cleanPct,
		})
	}
	charStatsMu.Unlock()

	sort.Slice(rows, func(i, j int) bool {
		missI := rows[i].Wrong + rows[i].Invalid
		missJ := rows[j].Wrong + rows[j].Invalid
		if missI != missJ {
			return missI > missJ
		}
		if rows[i].TimingFlaw != rows[j].TimingFlaw {
			return rows[i].TimingFlaw > rows[j].TimingFlaw
		}
		return rows[i].Sym < rows[j].Sym
	})

	return rows
}

// Handles ASCII, multi-byte European/Esperanto runes, and <PROSIGN> tokens
func splitExpectedSymbols(group []string) []string {
	s := strings.ToUpper(strings.Join(group, " "))
	var out []string
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		if runes[i] == '<' {
			end := i + 1
			for end < len(runes) && runes[end] != '>' {
				end++
			}
			if end < len(runes) {
				out = append(out, string(runes[i:end+1]))
				i = end
				continue
			}
		}
		out = append(out, string(runes[i]))
	}
	return out
}

type EchoResult struct {
	Chars      []string
	RawTimings []Pulse
	WordGaps   []time.Duration
	Stats      EchoStats
	Success    bool
	Error      string
}

type Pulse struct {
	Down     bool
	Duration time.Duration
}

var startTime time.Time

func GetSerialPorts() ([]string, error) {
	return serial.GetPortsList()
}

func decodeSymbol(pulses []Pulse, dot, dash time.Duration) string {
	var pattern string
	for _, p := range pulses {
		if p.Down {
			if p.Duration < (dot+dash)/2 {
				pattern += "."
			} else {
				pattern += "-"
			}
		}
	}
	if ch, ok := EchoMap[pattern]; ok {
		return ch
	}
	return ""
}

// Takes the already-open port `p` and `idleInputState` baseline.
func RunEcho(
	pin1 string,
	power string,
	pin2 string,
	lastGroup []string,
	groupSendMS int,
	responseMS int,
	tp TimingProfile,
	p serial.Port,
	idleInputState bool,
	keyDevice string,
) (EchoResult, error) {

	defer func() {
		if r := recover(); r != nil {
			log.Printf("CRITICAL PANIC CAUGHT in RunEcho: %v\n", r)
		}
	}()

	paddingArray := []float64{0.10, 0.25, 0.50, 1.00}
	var paddingFactor float64 = paddingArray[config.User.KeyTimePadding] // added to entire message duration

	groupSendMS = int(float64(groupSendMS) * (1 + paddingFactor))
	msgDur := time.Duration(groupSendMS) * time.Millisecond
	tol := tp.Tolerance
	dot := time.Duration(tp.DitDuration*1000) * time.Millisecond
	dash := time.Duration(tp.DahDuration*1000) * time.Millisecond
	charGap := time.Duration(tp.CharSpace*1000) * time.Millisecond
	wordGap := time.Duration(tp.WordSpace*1000) * time.Millisecond
	standardWordGap := time.Duration(tp.DitDuration*7*1000) * time.Millisecond

	expectedSyms := splitExpectedSymbols(lastGroup)
	ditMin := time.Duration(tp.DitDuration*(1-tol)*1000) * time.Millisecond
	ditMax := time.Duration(tp.DitDuration*(1+tol)*1000) * time.Millisecond
	dahMin := time.Duration(tp.DahDuration*(1-tol)*1000) * time.Millisecond
	dahMax := time.Duration(tp.DahDuration*(1+tol)*1000) * time.Millisecond
	eleMin := time.Duration(tp.InterElement*(1-tol)*1000) * time.Millisecond
	eleMax := time.Duration(tp.InterElement*(1+tol)*1000) * time.Millisecond

	charGapEff := time.Duration(float64(charGap) * (1 - tol/2))
	wordGapEff := time.Duration(float64(standardWordGap) * (1 - tol/2))
	oscFreq := float64(tp.Tone)

	osc, player := StartOscillator(oscFreq)
	if osc == nil || player == nil {
		log.Println("CRITICAL FAIL - osc or player is nil inside RunEcho!")
	} else {
		// FORCE SILENCE IMMEDIATELY UPON CREATION (Every Group)
		player.SetVolume(0.0)

		defer func() {
			if player != nil {
				player.SetVolume(0.0)
				time.Sleep(50 * time.Millisecond)
				player.Pause()
			}
		}()
	}

	if config.User.UseFarnsworth {
		return EchoResult{Success: false, Error: "farnsworth option error"}, nil
	}

	respDur := time.Duration(responseMS) * time.Millisecond
	minResp := 3 * wordGap // in case input is just single char words
	if respDur < minResp {
		respDur = minResp
	}

	// how long to wait for silence at the END to declare group finished
	// must be > 1 wordGap so doesn't cut off multi word
	// The longest gap legally allowed by Wordsworth + your UI Tolerance
	maxLegalWordGap := time.Duration(float64(tp.WordSpace*1000)*(1+tol)) * time.Millisecond

	if OnStatusUpdate != nil {
		OnStatusUpdate("ECHO:[white:#4CAF50:b] Key now... [-:-:-] ")
	}

	// Give the timeout that full duration plus a 500ms safety cushion
	tailTimeout := maxLegalWordGap + (500 * time.Millisecond)
	if tailTimeout < (500 * time.Millisecond) {
		tailTimeout = 500 * time.Millisecond
	}

	// Tell the UI to draw the green dummy block on the text line
	if OnEchoReadyCursor != nil && config.User.VisualFeedback {
		OnEchoReadyCursor(true)
	}

	responseDeadline := time.Now().Add(respDur) // CLOCK IS RUNNING

	minMsg := 1 * wordGap
	if msgDur < minMsg {
		msgDur = minMsg
	}

	hesitationTimeout := time.Duration(float64(wordGap)) * 4
	if hesitationTimeout < (500 * time.Millisecond) {
		hesitationTimeout = 500 * time.Millisecond
	}

	var pulses []Pulse
	var chars []string

	// TRACKER ARRAYS FOR COACHING
	var resDits []time.Duration
	var resDahs []time.Duration
	var resEleGaps []time.Duration
	var resCharGaps []time.Duration
	var resWordGaps []time.Duration

	// 1. APPLY POWER TO THE LINE
	useDTR := (power == "DTR") || config.User.KeyParasiticPower
	useRTS := (power == "RTS") || config.User.KeyParasiticPower
	_ = p.SetDTR(useDTR)
	_ = p.SetRTS(useRTS)

	// 2. HANDLE KEYER REVERSE
	ditPin := pin1
	dahPin := pin2
	if config.User.KeyerReversed && strings.ToLower(keyDevice) != "cootie" {
		ditPin = pin2
		dahPin = pin1
	}

	getPinState := func(pin string, ms *serial.ModemStatusBits) bool {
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

	isKeyDown := func(ms *serial.ModemStatusBits) bool {
		state1 := getPinState(ditPin, ms)
		down1 := (state1 != idleInputState)

		if strings.ToLower(keyDevice) == "cootie" {
			state2 := getPinState(dahPin, ms)
			down2 := (state2 != idleInputState)
			return down1 || down2 // Cootie closes circuit on either paddle hit
		}

		return down1 // Straight key only checks the primary pin
	}
	// ---------------------------------

	ms, err := p.GetModemStatusBits()
	if err != nil {
		log.Println("EXITING: Initial modem read error:", err)
		return EchoResult{Success: false, Error: "modem read error"}, err
	}

	// Force baseline synchronization
	idleInputState = config.User.KeyLineIdlePolarity
	lastState := isKeyDown(ms)

	// Wait for key-up if the operator keyed early (never flip polarity)
	for lastState {
		if IsStopping || ForceEchoRetry || ForceEchoFinish || ForceEchoRest {
			return EchoResult{Success: false, Error: "retry"}, nil
		}

		ms, err = p.GetModemStatusBits()
		if err != nil {
			return EchoResult{Success: false, Error: "modem read error"}, err
		}

		lastState = isKeyDown(ms)
		time.Sleep(1 * time.Millisecond)
	}

	lastChange := time.Now()
	started := false
	var messageDeadline time.Time
	minPulseFilter := 15 * time.Millisecond

	// EXTRACTED GRADER FUNCTION
	grade := func(arr []time.Duration, targetSec float64) (int, int, int, float64) {
		s, l, p := 0, 0, 0
		var sumMs float64
		tMin := time.Duration(targetSec*(1-tol)*1000) * time.Millisecond
		tMax := time.Duration(targetSec*(1+tol)*1000) * time.Millisecond
		for _, d := range arr {
			sumMs += float64(d) / float64(time.Millisecond)
			if d < tMin {
				s++
			} else if d > tMax {
				l++
			} else {
				p++
			}
		}
		return s, l, p, sumMs
	}

	compileStats := func() EchoStats {
		stats := EchoStats{}
		stats.ShortDits, stats.LongDits, stats.PerfectDits, stats.SumDitMs = grade(resDits, tp.DitDuration)
		stats.ShortDahs, stats.LongDahs, stats.PerfectDahs, stats.SumDahMs = grade(resDahs, tp.DahDuration)
		stats.ShortElementGaps, stats.LongElementGaps, stats.PerfectElementGaps, stats.SumElementGapsMs = grade(resEleGaps, tp.InterElement)
		stats.ShortCharGaps, stats.LongCharGaps, stats.PerfectCharGaps, stats.SumCharGapsMs = grade(resCharGaps, tp.CharSpace)

		var sumWordMs float64
		// Floor is based on Standard gap (e.g., 420ms - tolerance)
		wMin := time.Duration(float64(standardWordGap) * (1 - tol))

		// Ceiling is based on the massive Wordsworth gap (e.g., 840ms + tolerance)
		wMax := time.Duration(float64(wordGap) * (1 + tol))

		stats.ShortWordGaps, stats.LongWordGaps, stats.PerfectWordGaps = 0, 0, 0
		for _, d := range resWordGaps {
			sumWordMs += float64(d) / float64(time.Millisecond)
			if d < wMin {
				stats.ShortWordGaps++
			} else if d > wMax {
				stats.LongWordGaps++
			} else {
				stats.PerfectWordGaps++
			}
		}
		stats.SumWordGapsMs = sumWordMs
		stats.TotalWords = stats.ShortWordGaps + stats.LongWordGaps + stats.PerfectWordGaps + 1 // 1 added since no last WS
		stats.TotalChars = stats.ShortCharGaps + stats.LongCharGaps + stats.PerfectCharGaps + 1

		for _, c := range chars {
			if c == "*" {
				stats.InvalidSymbols++
			}
		}
		return stats
	}

	for {
		// UI INTERRUPT CHECKS (Proactively catch BS and ENTER)
		if ForceEchoRetry {
			ForceEchoRetry = false
			return EchoResult{Chars: chars, RawTimings: pulses, Success: false, Error: "retry", Stats: EchoStats{Retries: 1}}, nil
		}

		if ForceEchoFinish || AutoNextAction == '\n' {
			ForceEchoFinish = false
			AutoNextAction = 0
			return EchoResult{Chars: chars, RawTimings: pulses, WordGaps: resWordGaps, Stats: compileStats(), Success: true, Error: "early_finish"}, nil
		}

		ms, err = p.GetModemStatusBits()
		if err != nil {
			return EchoResult{Success: false, Error: "modem read error"}, err
		}

		keyDown := isKeyDown(ms)

		if !started {
			if keyDown {
				started = true

				// The user started! Wipe the green dummy block instantly.
				if OnEchoReadyCursor != nil && config.User.VisualFeedback {
					OnEchoReadyCursor(false)
				}
				if OnStatusUpdate != nil {
					OnStatusUpdate("ECHO: ")
				}

				startTime = time.Now()
				messageDeadline = startTime.Add(msgDur + tailTimeout)
				lastChange = time.Now()
				pulses = pulses[:0]
			} else if time.Now().After(responseDeadline) {
				// User timed out before starting. Wipe the green dummy block!
				if OnEchoReadyCursor != nil && config.User.VisualFeedback {
					OnEchoReadyCursor(false)
				}
				return EchoResult{Success: false, Error: "no start"}, nil
			}
		}

		if started && time.Now().After(messageDeadline) {
			if config.User.EchoAutoRetry {
				return EchoResult{
					Chars:      chars,
					RawTimings: pulses,
					Stats:      compileStats(),
					Success:    false,
					Error:      "auto_retry",
				}, nil
			}
			return EchoResult{Chars: chars, RawTimings: pulses, WordGaps: resWordGaps, Stats: compileStats(), Success: false, Error: "too slow"}, nil
		}

		if keyDown != lastState {
			now := time.Now()
			dur := now.Sub(lastChange)

			if dur < minPulseFilter {
				time.Sleep(1 * time.Millisecond)
				continue
			}

			lastChange = now
			pulses = append(pulses, Pulse{Down: lastState, Duration: dur})

			if keyDown {
				if started && len(chars) > 0 {
					if len(pulses) == 1 {
						if dur >= wordGapEff {
							resWordGaps = append(resWordGaps, dur)
						} else if dur >= charGapEff {
							resCharGaps = append(resCharGaps, dur)
						}
					}
				}

				if player != nil {
					if config.User.SideTone {
						player.SetVolume(1.0)
					} else {
						player.SetVolume(0.0)
					}
				}
			} else {
				if player != nil {
					player.SetVolume(0.0)
				}
			}

			lastState = keyDown
		}

		if !keyDown && started {
			gap := time.Since(lastChange)

			if gap > charGapEff && len(pulses) > 0 {
				hasTimingFlaw := false
				for i, p := range pulses {
					if p.Down {
						if p.Duration < (dot+dash)/2 {
							resDits = append(resDits, p.Duration)
							if p.Duration < ditMin || p.Duration > ditMax {
								hasTimingFlaw = true
							}
						} else {
							resDahs = append(resDahs, p.Duration)
							if p.Duration < dahMin || p.Duration > dahMax {
								hasTimingFlaw = true
							}
						}
					} else {
						if i != 0 {
							resEleGaps = append(resEleGaps, p.Duration)
							if p.Duration < eleMin || p.Duration > eleMax {
								hasTimingFlaw = true
							}
						}
					}
				}

				decodedStr := decodeSymbol(pulses, dot, dash)
				if decodedStr == "" {
					decodedStr = "*"
				}

				// Record per-symbol analytics
				if len(chars) < len(expectedSyms) {
					expSym := expectedSyms[len(chars)]
					isInvalid := (decodedStr == "*")
					isWrong := (!isInvalid && strings.ToUpper(decodedStr) != expSym)
					recordCharStat(expSym, isWrong, isInvalid, hasTimingFlaw)
				}

				// --- NEW AUTORETRY LOGIC ---
				if config.User.EchoAutoRetry {
					isInvalid := decodedStr == "*"
					isMismatch := false

					expectedString := strings.Join(lastGroup, " ")

					if decodedStr != "*" {
						if len(chars) >= len(expectedString) {
							// They typed an extra character beyond the expected length!
							isMismatch = true
						} else {
							expectedChar := string(expectedString[len(chars)])
							if decodedStr != expectedChar {
								isMismatch = true
							}
						}
					}

					if isInvalid || isMismatch {
						// Kill the sidetone immediately
						if player != nil {
							player.SetVolume(0.0)
						}

						// Append the bad character so stats/UI reflect the failure before the wipe
						chars = append(chars, decodedStr)
						if OnEchoCharDecoded != nil && config.User.VisualFeedback {
							OnEchoCharDecoded(decodedStr)
						}
						return EchoResult{
							Chars:      chars,
							RawTimings: pulses,
							Stats:      compileStats(),
							Success:    false,
							Error:      "auto_retry",
						}, nil
					}
				}
				// --- END AUTORETRY LOGIC ---

				if decodedStr != "" {
					// 1. Append the decoded character
					chars = append(chars, decodedStr)

					// 2. Update the UI
					if OnEchoCharDecoded != nil && config.User.VisualFeedback {
						go func(c string) {
							defer func() { _ = recover() }()
							OnEchoCharDecoded(c)
						}(decodedStr)
					}

					// 3. --- SMART QUICK-EXIT ---
					actualStr := strings.Join(strings.Fields(strings.Join(chars, "")), " ")
					expectedStr := strings.Join(lastGroup, " ")
					if actualStr == expectedStr {
						return EchoResult{Chars: chars, RawTimings: pulses, WordGaps: resWordGaps, Stats: compileStats(), Success: true, Error: ""}, nil
					}
					// ---------------------------
				}
				pulses = pulses[:0]
			}

			if gap > wordGapEff {
				if len(chars) > 0 && chars[len(chars)-1] != " " {

					// --- NEW: HESITATION / GHOST SPACE CHECK ---
					if config.User.EchoAutoRetry {
						expectedString := strings.Join(lastGroup, " ")
						isHesitationError := false

						if len(chars) >= len(expectedString) {
							// They paused after typing too many characters
							isHesitationError = true
						} else {
							expectedChar := string(expectedString[len(chars)])
							if expectedChar != " " {
								// We expected a letter, but they paused too long, generating a space!
								isHesitationError = true
							}
						}

						if isHesitationError {
							if player != nil {
								player.SetVolume(0.0) // Kill sidetone instantly
							}

							chars = append(chars, " ") // Append the bad space so the UI shows the gap
							if OnEchoCharDecoded != nil && config.User.VisualFeedback {
								go func() {
									defer func() { _ = recover() }()
									OnEchoCharDecoded(" ")
								}()
							}

							return EchoResult{
								Chars:      chars,
								RawTimings: pulses,
								Stats:      compileStats(),
								Success:    false,
								Error:      "auto_retry",
							}, nil
						}
					}
					// -------------------------------------------

					chars = append(chars, " ")

					if OnEchoCharDecoded != nil && config.User.VisualFeedback {
						go func() {
							defer func() { _ = recover() }()
							OnEchoCharDecoded(" ")
						}()
					}
				}

				if gap > tailTimeout {
					expectedString := strings.Join(lastGroup, " ")
					actualStr := strings.Join(strings.Fields(strings.Join(chars, "")), " ")

					// Catch-all: If it times out and they don't match perfectly, FORCE a retry.
					if config.User.EchoAutoRetry && actualStr != expectedString {
						return EchoResult{
							Chars:      chars,
							RawTimings: pulses,
							Stats:      compileStats(),
							Success:    false,
							Error:      "auto_retry",
						}, nil
					}

					return EchoResult{Chars: chars, RawTimings: pulses, WordGaps: resWordGaps, Stats: compileStats(), Success: true, Error: ""}, nil
				}
			}
		}
		time.Sleep(1 * time.Millisecond)
	}
}

// EchoPortDecision describes the result of scanning serial ports for CTS support.
type EchoPortDecision struct {
	SelectedPort string
	NeedModal    bool
	Err          error
	CTSPorts     []string
}
