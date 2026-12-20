package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"math"
	"os/exec"
	"sync"
	"time"
)

const (
	sampleRate   = 48000
	channels     = 2
	bytesPerSamp = 2 // S16_LE
	frameBytes   = channels * bytesPerSamp
	chunkFrames  = 1024 // ~21 ms per chunk
	chunkBytes   = chunkFrames * frameBytes

	piperRate = 22050
	duckLevel = 0.20 // 20% BT volume during TTS
	fadeMs    = 50   // 50 ms smooth fade
)

// Ring-like thread-safe PCM byte queue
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
	// Drop oldest audio if buffer grows too large (prevents runaway latency)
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
		// Shift remaining bytes to front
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
	btQueue  = newPCMQueue(sampleRate * frameBytes / 2)  // max 500 ms BT buffer
	ttsQueue = newPCMQueue(sampleRate * frameBytes * 10) // max 10 s TTS buffer
)

// startBluetoothCapture runs bluealsa-aplay outputting raw PCM to stdout
func startBluetoothCapture() {
	go func() {
		buf := make([]byte, chunkBytes)
		for {
			cmd := exec.Command(
				"/usr/bin/bluealsa-aplay",
				"--single-audio",
				"--pcm=default",
				"-D", "plughw:CARD=Headphones,DEV=0", // overridden below via --raw?
				"00:00:00:00:00:00",
			)
			// Note: bluealsa-aplay prints audio to ALSA, not stdout.
			// Use arecord on BlueALSA's capture PCM instead (cleanest raw stdout):
			cmd = exec.Command(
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

// speakText runs Piper TTS, resamples 22050 Hz mono -> 48000 Hz stereo, and queues it
func speakText(text string) error {
	cmd := exec.Command(
		"/usr/bin/piper",
		"--model", "/opt/piper/en_US-lessac-medium.onnx",
		"--output-raw",
	)
	cmd.Stdin = bytes.NewBufferString(text + "\n")
	rawMono, err := cmd.Output()
	if err != nil {
		return err
	}
	stereo48k := resampleMonoToStereo48k(rawMono, piperRate)
	ttsQueue.Write(stereo48k)
	return nil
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
	go startBTAgent()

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

	startBluetoothCapture()

	// Optional: trigger TTS from stdin during testing (swap with /dev/ttyS0 later)
	go func() {
		scanner := bufio.NewScanner(bytes.NewReader(nil)) // replace with serial.Open("/dev/ttyS0")
		for scanner.Scan() {
			if err := speakText(scanner.Text()); err != nil {
				log.Printf("TTS error: %v", err)
			}
		}
	}()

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
			// Smooth per-sample gain ramp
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
