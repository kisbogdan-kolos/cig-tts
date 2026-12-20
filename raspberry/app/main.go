package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	serialDevice = "/dev/ttyS0"
	serialBaud   = 115200
	defaultLang  = "en"

	espeakRate  = 22050 // default WAV sample rate from espeak-ng/espeak --stdout
	espeakSpeed = "160" // words per minute (default is 175)

	sampleRate   = 48000
	channels     = 2
	bytesPerSamp = 2 // S16_LE
	frameBytes   = channels * bytesPerSamp
	chunkFrames  = 1024 // ~21 ms per chunk
	chunkBytes   = chunkFrames * frameBytes

	duckLevel = 0.20 // 20% BT volume during TTS
	fadeMs    = 50   // 50 ms smooth fade
)

// Optional friendly mappings to espeak-ng voice names.
// Any code not listed here is passed directly to -v (e.g. "hu", "de", "fr", "es").
var voiceAliases = map[string]string{
	"en":    "en-us",
	"en-gb": "en-gb",
	"en-us": "en-us",
	"hu":    "hu",
	"de":    "de",
	"fr":    "fr",
	"es":    "es",
}

type serialMessage struct {
	Type string `json:"type"`
	Lang string `json:"lang"`
	Text string `json:"text"`
}

type ttsRequest struct {
	lang string
	text string
}

// Thread-safe PCM byte queue
type pcmQueue struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func newPCMQueue(maxBytes int) *pcmQueue {
	return &pcmQueue{max: maxBytes}
}

func (q *pcmQueue) Write(p []byte) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.buf = append(q.buf, p...)
	if len(q.buf) > q.max {
		drop := len(q.buf) - q.max
		drop -= drop % frameBytes
		q.buf = q.buf[drop:]
	}
}

func (q *pcmQueue) ReadChunk(dst []byte) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := copy(dst, q.buf)
	if n > 0 {
		rem := len(q.buf) - n
		copy(q.buf[:rem], q.buf[n:])
		q.buf = q.buf[:rem]
	}
	return n
}

func (q *pcmQueue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.buf)
}

var (
	btQueue   = newPCMQueue(sampleRate * frameBytes / 2)  // max 500 ms BT buffer
	ttsQueue  = newPCMQueue(sampleRate * frameBytes * 15) // max 15 s TTS buffer
	ttsReqCh  = make(chan ttsRequest, 16)
	espeakBin string
)

func resolveEspeakBinary() (string, error) {
	for _, name := range []string{"espeak-ng", "espeak"} {
		if path, err := exec.LookPath(name); err == nil {
			return path, nil
		}
	}
	return "", fmt.Errorf("neither espeak-ng nor espeak found in PATH")
}

func resolveVoice(lang string) string {
	l := strings.ToLower(strings.TrimSpace(lang))
	l = strings.ReplaceAll(l, "_", "-")
	if l == "" {
		l = defaultLang
	}
	if v, ok := voiceAliases[l]; ok {
		return v
	}
	// Pass unknown codes through directly (e.g. "it", "pl", "nl"); espeak-ng handles them
	return l
}

func enqueueTTS(lang, text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	lang = strings.ToLower(strings.TrimSpace(lang))
	if lang == "" {
		lang = defaultLang
	}
	select {
	case ttsReqCh <- ttsRequest{lang: lang, text: text}:
	default:
		log.Printf("TTS queue full, dropping message: %q", text)
	}
}

func startTTSWorker() {
	go func() {
		for req := range ttsReqCh {
			if err := speakText(req.lang, req.text); err != nil {
				log.Printf("TTS error (%s, %q): %v", req.lang, req.text, err)
			}
		}
	}()
}

// startBluetoothCapture reads raw S16_LE stereo PCM from BlueALSA via arecord
func startBluetoothCapture() {
	go func() {
		buf := make([]byte, chunkBytes)
		for {
			cmd := exec.Command(
				"/usr/bin/arecord",
				"-D", "bluealsa",
				"-f", "S16_LE",
				"-r", fmt.Sprintf("%d", sampleRate),
				"-c", fmt.Sprintf("%d", channels),
				"-t", "raw",
				"-q",
			)
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				log.Printf("BT capture pipe error: %v", err)
				time.Sleep(time.Second)
				continue
			}
			if err := cmd.Start(); err != nil {
				log.Printf("BT capture start error: %v", err)
				time.Sleep(time.Second)
				continue
			}
			for {
				n, err := io.ReadFull(stdout, buf)
				if n > 0 {
					btQueue.Write(buf[:n])
				}
				if err != nil {
					break
				}
			}
			_ = cmd.Wait()
			time.Sleep(500 * time.Millisecond)
		}
	}()
}

func configureSerial(path string, baud int) error {
	out, err := exec.Command(
		"stty", "-F", path,
		fmt.Sprintf("%d", baud),
		"raw", "clocal", "-echo", "-echoe", "-echok", "-crtscts",
	).CombinedOutput()
	if err != nil {
		return fmt.Errorf("stty failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func readSerialLoop(path string) error {
	if err := configureSerial(path, serialBaud); err != nil {
		return err
	}

	f, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()

	log.Printf("Serial: listening on %s at %d baud", path, serialBaud)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		var msg serialMessage
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			log.Printf("Serial: invalid JSON %q: %v", line, err)
			continue
		}

		if strings.ToLower(msg.Type) != "tts" {
			log.Printf("Serial: ignoring message type %q", msg.Type)
			continue
		}

		enqueueTTS(msg.Lang, msg.Text)
	}
	return scanner.Err()
}

func startSerialReader() {
	go func() {
		for {
			if err := readSerialLoop(serialDevice); err != nil {
				log.Printf("Serial: reader error: %v", err)
			}
			time.Sleep(time.Second)
		}
	}()
}

// speakText runs espeak-ng/espeak, strips the 44-byte WAV header, and streams resampled PCM
func speakText(lang, text string) error {
	voice := resolveVoice(lang)
	cmd := exec.Command(espeakBin, "--stdout", "-v", voice, "-s", espeakSpeed)
	cmd.Stdin = bytes.NewBufferString(text + "\n")

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}

	// Strip standard 44-byte RIFF/WAVE header (22050 Hz, mono, S16_LE)
	wavHeader := make([]byte, 44)
	if _, err := io.ReadFull(stdout, wavHeader); err != nil {
		_ = cmd.Wait()
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return nil
		}
		return fmt.Errorf("failed reading WAV header: %w", err)
	}

	rawBuf := make([]byte, 2048) // ~46 ms at 22050 Hz mono
	var carry []byte

	for {
		n, err := stdout.Read(rawBuf)
		if n > 0 {
			chunk := rawBuf[:n]
			if len(carry) > 0 {
				chunk = append(carry, chunk...)
				carry = nil
			}
			// Keep even byte count for 16-bit S16_LE samples
			if len(chunk)%2 != 0 {
				carry = []byte{chunk[len(chunk)-1]}
				chunk = chunk[:len(chunk)-1]
			}
			if len(chunk) >= 4 {
				ttsQueue.Write(resampleMonoToStereo48k(chunk, espeakRate))
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			_ = cmd.Wait()
			return err
		}
	}

	return cmd.Wait()
}

// Linear interpolation resampler: srcRate mono S16_LE -> 48000 Hz stereo S16_LE
func resampleMonoToStereo48k(mono []byte, srcRate int) []byte {
	srcSamples := len(mono) / 2
	if srcSamples < 2 {
		return nil
	}
	ratio := float64(srcRate) / float64(sampleRate)
	dstFrames := int(float64(srcSamples) / ratio)
	out := make([]byte, dstFrames*frameBytes)

	for i := 0; i < dstFrames; i++ {
		pos := float64(i) * ratio
		idx := int(pos)
		if idx >= srcSamples-1 {
			idx = srcSamples - 2
		}
		frac := pos - float64(idx)

		s0 := int16(binary.LittleEndian.Uint16(mono[idx*2:]))
		s1 := int16(binary.LittleEndian.Uint16(mono[(idx+1)*2:]))
		val := int16(float64(s0)*(1.0-frac) + float64(s1)*frac)

		off := i * frameBytes
		binary.LittleEndian.PutUint16(out[off:], uint16(val))
		binary.LittleEndian.PutUint16(out[off+2:], uint16(val))
	}
	return out
}

func clamp16(v float64) int16 {
	if v > math.MaxInt16 {
		return math.MaxInt16
	}
	if v < math.MinInt16 {
		return math.MinInt16
	}
	return int16(v)
}

func main() {
	var err error
	espeakBin, err = resolveEspeakBinary()
	if err != nil {
		log.Fatalf("TTS init failed: %v", err)
	}
	log.Printf("TTS: using %s", espeakBin)

	// Single process owning the 3.5mm jack
	aplay := exec.Command(
		"/usr/bin/aplay",
		"-D", "plughw:CARD=Headphones,DEV=0",
		"-f", "S16_LE",
		"-r", fmt.Sprintf("%d", sampleRate),
		"-c", fmt.Sprintf("%d", channels),
		"-t", "raw",
		"-q",
	)
	outPipe, err := aplay.StdinPipe()
	if err != nil {
		log.Fatalf("aplay pipe failed: %v", err)
	}
	if err := aplay.Start(); err != nil {
		log.Fatalf("aplay start failed: %v", err)
	}
	defer func() {
		_ = outPipe.Close()
		_ = aplay.Wait()
	}()

	startTTSWorker()
	startBluetoothCapture()
	startSerialReader()
	go startBTAgent()

	// Audio mixer loop
	btChunk := make([]byte, chunkBytes)
	ttsChunk := make([]byte, chunkBytes)
	mixChunk := make([]byte, chunkBytes)

	btGain := 1.0
	fadeStep := (1.0 - duckLevel) / (float64(sampleRate) * (fadeMs / 1000.0))

	ticker := time.NewTicker(time.Duration(chunkFrames) * time.Second / sampleRate)
	defer ticker.Stop()

	for range ticker.C {
		btN := btQueue.ReadChunk(btChunk)
		ttsN := ttsQueue.ReadChunk(ttsChunk)

		targetGain := 1.0
		if ttsN > 0 || ttsQueue.Len() > 0 {
			targetGain = duckLevel
		}

		for f := 0; f < chunkFrames; f++ {
			if btGain > targetGain {
				btGain -= fadeStep
				if btGain < targetGain {
					btGain = targetGain
				}
			} else if btGain < targetGain {
				btGain += fadeStep
				if btGain > targetGain {
					btGain = targetGain
				}
			}

			off := f * frameBytes
			var btL, btR, ttsL, ttsR int16
			if off+frameBytes <= btN {
				btL = int16(binary.LittleEndian.Uint16(btChunk[off:]))
				btR = int16(binary.LittleEndian.Uint16(btChunk[off+2:]))
			}
			if off+frameBytes <= ttsN {
				ttsL = int16(binary.LittleEndian.Uint16(ttsChunk[off:]))
				ttsR = int16(binary.LittleEndian.Uint16(ttsChunk[off+2:]))
			}

			mixL := clamp16(float64(btL)*btGain + float64(ttsL))
			mixR := clamp16(float64(btR)*btGain + float64(ttsR))

			binary.LittleEndian.PutUint16(mixChunk[off:], uint16(mixL))
			binary.LittleEndian.PutUint16(mixChunk[off+2:], uint16(mixR))
		}

		if _, err := outPipe.Write(mixChunk); err != nil {
			log.Printf("aplay write error: %v", err)
			return
		}
	}
}
