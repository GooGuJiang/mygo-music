package player

import (
	"embed"
	"encoding/binary"
	"errors"
	"math"
	"time"
)

//go:embed metronome_assets/*.wav
var metronomeAssets embed.FS

// MetronomeSound describes one selectable click source.
type MetronomeSound struct {
	ID    string
	Label string
}

var metronomeSoundOptions = []MetronomeSound{
	{ID: "synth", Label: "Synthetic click"},
	{ID: "osu-lazer", Label: "osu!lazer"},
}

type metronomeSample struct {
	rate    int
	regular []float32
	accent  []float32
}

var metronomeSamples = loadMetronomeSamples()

func loadMetronomeSamples() map[string]*metronomeSample {
	assets := map[string][2]string{
		"osu-lazer": {"metronome_assets/metronome-tick.wav", "metronome_assets/metronome-tick-downbeat.wav"},
	}
	out := make(map[string]*metronomeSample, len(assets))
	for id, names := range assets {
		regular, rate, err := readMetronomeWAV(mustMetronomeAsset(names[0]))
		if err != nil {
			continue
		}
		accent, accentRate, err := readMetronomeWAV(mustMetronomeAsset(names[1]))
		if err != nil || accentRate != rate {
			continue
		}
		out[id] = &metronomeSample{rate: rate, regular: regular, accent: accent}
	}
	return out
}

func mustMetronomeAsset(name string) []byte {
	b, _ := metronomeAssets.ReadFile(name)
	return b
}

func readMetronomeWAV(b []byte) ([]float32, int, error) {
	if len(b) < 44 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, 0, errors.New("metronome: invalid WAV")
	}
	var rate int
	var channels, bits int
	var data []byte
	for off := 12; off+8 <= len(b); {
		size := int(binary.LittleEndian.Uint32(b[off+4 : off+8]))
		end := min(len(b), off+8+size)
		switch string(b[off : off+4]) {
		case "fmt ":
			if end-off < 24 {
				return nil, 0, errors.New("metronome: short fmt")
			}
			format := binary.LittleEndian.Uint16(b[off+8 : off+10])
			channels = int(binary.LittleEndian.Uint16(b[off+10 : off+12]))
			rate = int(binary.LittleEndian.Uint32(b[off+12 : off+16]))
			bits = int(binary.LittleEndian.Uint16(b[off+22 : off+24]))
			if format != 1 || channels < 1 || bits != 16 || rate <= 0 {
				return nil, 0, errors.New("metronome: unsupported WAV")
			}
		case "data":
			data = b[off+8 : end]
		}
		off = end
		if size&1 != 0 {
			off++
		}
	}
	if len(data) < 2*channels {
		return nil, 0, errors.New("metronome: empty WAV")
	}
	frames := len(data) / (2 * channels)
	samples := make([]float32, frames*2)
	for i := range frames {
		left := int16(binary.LittleEndian.Uint16(data[i*2*channels:]))
		right := left
		if channels > 1 {
			right = int16(binary.LittleEndian.Uint16(data[i*2*channels+2:]))
		}
		samples[2*i], samples[2*i+1] = float32(left)/32768, float32(right)/32768
	}
	return samples, rate, nil
}

// MetronomeSounds returns the available click sources.
func MetronomeSounds() []MetronomeSound {
	return append([]MetronomeSound(nil), metronomeSoundOptions...)
}

func (p *Player) MetronomeSound() string {
	if p.metronomeSound == "" {
		return "synth"
	}
	return p.metronomeSound
}

// SetMetronomeSound changes the click source for the current and next track.
func (p *Player) SetMetronomeSound(id string) {
	if id != "synth" {
		if _, ok := metronomeSamples[id]; !ok {
			id = "synth"
		}
	}
	p.metronomeSound = id
	p.applyMetronome()
}

func (p *Player) MetronomeEcho() bool { return p.metronomeEcho }

func (p *Player) SetMetronomeEcho(on bool) {
	p.metronomeEcho = on
	p.applyMetronome()
}

// MetronomePulse reports the fading beat indicator, from zero to one.
func (p *Player) MetronomePulse() float64 {
	if !p.playing {
		return 0
	}
	s, ok := p.stream.(*demucsStream)
	if !ok {
		return 0
	}
	timeline := s.rhythm.Load()
	if timeline == nil {
		return 0
	}
	at := p.Position()
	const fade = 180 * time.Millisecond
	var pulse time.Duration = -1
	for _, event := range timeline.events {
		age := at - event.at
		if age >= 0 && age < fade {
			pulse = age
		}
	}
	if pulse < 0 {
		return 0
	}
	return math.Pow(1-pulse.Seconds()/fade.Seconds(), 2)
}

// MetronomeSwing returns the pointer angle in degrees for the player icon.
// The phase uses adjacent detected beats, so it follows the current tempo
// without changing the audio clock or introducing a second unsynchronised
// player.
func (p *Player) MetronomeSwing() float64 {
	if !p.playing {
		return 0
	}
	at := p.Position()
	var period time.Duration
	var since time.Duration
	beatIndex := 0
	haveBeatIndex := false
	if p.watch != nil && p.watch.rhythm != nil {
		if timeline := p.watch.rhythm.rhythm.Load(); timeline != nil {
			last := -1
			for i, event := range timeline.events {
				if event.at > at {
					break
				}
				last = i
			}
			if last >= 0 && last+1 < len(timeline.events) {
				period = timeline.events[last+1].at - timeline.events[last].at
				since = at - timeline.events[last].at
				beatIndex = last
				haveBeatIndex = true
			}
		}
	}
	if period <= 0 || period > 2*time.Second {
		if bpm := p.BPM(); bpm > 0 {
			period = time.Minute / time.Duration(bpm)
			since = at % period
		}
	}
	if period <= 0 {
		// Keep the arm moving while the first rhythm window is still being
		// analysed. The audio click remains disabled until a real grid exists.
		period = 500 * time.Millisecond
		since = at % period
	}
	// Match osu!lazer's beat sync guard. Very short beat lengths are folded
	// into a usable visual period instead of making the animation disappear.
	for period < 50*time.Millisecond {
		period *= 2
	}
	phase := max(0, min(1, float64(since)/float64(period)))
	if !haveBeatIndex {
		beatIndex = int(at / period)
	}
	// Alternate the travel direction at every beat. The arm reaches an
	// endpoint at the boundary and starts the next beat from that same
	// endpoint, so there is no snap back to the right.
	if beatIndex&1 == 0 {
		return -24 + 48*phase
	}
	return 24 - 48*phase
}
