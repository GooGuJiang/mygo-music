package player

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"math/cmplx"
	"time"
	"unsafe"
)

const (
	chordFrameDuration = time.Duration(2048) * time.Second / 22050 // ~92.88 ms
	chordUnknownID     = 168
	chordNoneID        = 169
)

var errChordUnavailable = errors.New("ChordNet model is unavailable")

type chordFrame struct {
	at         time.Duration
	chordID    int32
	confidence float32
	chroma     [12]float64
}

type rawChordFrame struct {
	chordID    int32
	confidence float32
	chroma     [12]float32
}

func (w *demucsWorker) analyzeChords(rate int, mono []float32) ([]chordFrame, error) {
	if !w.chord {
		return nil, errChordUnavailable
	}
	if len(mono) == 0 {
		return nil, nil
	}
	if w.abort != nil {
		defer time.AfterFunc(20*time.Second, w.abort).Stop()
	}
	var header [8]byte
	binary.LittleEndian.PutUint32(header[0:4], (3<<29)|uint32(len(mono)))
	binary.LittleEndian.PutUint32(header[4:8], uint32(rate))
	if _, err := w.input.Write(header[:]); err != nil {
		return nil, err
	}
	mBytes := unsafe.Slice((*byte)(unsafe.Pointer(&mono[0])), 4*len(mono))
	if _, err := w.input.Write(mBytes); err != nil {
		return nil, err
	}
	var count int32
	if err := binary.Read(w.output, binary.LittleEndian, &count); err != nil {
		return nil, err
	}
	if count == -1 {
		w.chord = false
		return nil, errChordUnavailable
	}
	if count <= 0 || count > 16384 {
		return nil, nil
	}
	raw := make([]rawChordFrame, count)
	if _, err := io.ReadFull(w.output, unsafe.Slice((*byte)(unsafe.Pointer(&raw[0])), int(count)*int(unsafe.Sizeof(rawChordFrame{})))); err != nil {
		return nil, err
	}
	frames := make([]chordFrame, count)
	for i, r := range raw {
		frames[i] = chordFrame{
			at:         time.Duration(i) * chordFrameDuration,
			chordID:    r.chordID,
			confidence: r.confidence,
		}
		for pc := range 12 {
			frames[i].chroma[pc] = float64(r.chroma[pc])
		}
	}
	return frames, nil
}

// analyzeAutomixChords runs ChordNet 2E1D on a stereo excerpt (arithmetic-mean downmix) and stamps timestamps from start.
func analyzeAutomixChords(ctx context.Context, engine *demucsEngine, stereo []float32, rate int, start time.Duration) []chordFrame {
	if engine == nil || !engine.chord.Load() || len(stereo) < 2*rate {
		return nil
	}
	mono := make([]float32, len(stereo)/2)
	for i := range mono {
		l, r := stereo[2*i], stereo[2*i+1]
		if math.IsNaN(float64(l)) || math.IsInf(float64(l), 0) {
			l = 0
		}
		if math.IsNaN(float64(r)) || math.IsInf(float64(r), 0) {
			r = 0
		}
		mono[i] = 0.5 * (l + r)
	}
	res := engine.request(demucsJob{ctx: ctx, rate: rate, mono: mono, chord: true})
	if res.err != nil || len(res.chordRes) == 0 {
		return nil
	}
	for i := range res.chordRes {
		res.chordRes[i].at += start
	}
	return res.chordRes
}

// chordRootAndQuality decodes a ChordMini 170-class chord ID into root (0=C..11=B) and quality (0..13).
func chordRootAndQuality(id int32) (root, quality int, ok bool) {
	if id < 0 || id >= chordUnknownID {
		return 0, 0, false
	}
	return int(id) / 14, int(id) % 14, true
}

var (
	chordRootNames    = [12]string{"C", "C#", "D", "D#", "E", "F", "F#", "G", "G#", "A", "A#", "B"}
	chordQualityNames = [14]string{"m", "", "dim", "aug", "m6", "6", "m7", "mM7", "maj7", "7", "dim7", "m7b5", "sus2", "sus4"}
)

// chordDisplayName formats a ChordMini 170-class ID as a musician-friendly chord symbol (or "" for X/N).
func chordDisplayName(id int32) string {
	root, quality, ok := chordRootAndQuality(id)
	if !ok {
		return ""
	}
	return chordRootNames[root] + chordQualityNames[quality]
}

// mergeChordFrames converts raw ~93 ms ChordNet frames into clean, non-flickering chord spans.
func mergeChordFrames(frames []chordFrame, duration time.Duration) []TrackChord {
	if len(frames) == 0 {
		return nil
	}
	var raw []TrackChord
	for i, f := range frames {
		name := ""
		if f.confidence >= 0.25 {
			name = chordDisplayName(f.chordID)
		}
		start := f.at
		end := start + chordFrameDuration
		if i+1 < len(frames) {
			end = frames[i+1].at
		} else if duration > start {
			end = min(duration, end)
		}
		if end <= start {
			continue
		}
		if len(raw) > 0 && raw[len(raw)-1].Name == name {
			raw[len(raw)-1].End = end
		} else {
			raw = append(raw, TrackChord{Start: start, End: end, Name: name})
		}
	}
	// Absorb tiny < 260 ms flicker spans into their preceding span for steady real-time display.
	out := make([]TrackChord, 0, len(raw))
	for _, span := range raw {
		if len(out) > 0 && span.End-span.Start < 260*time.Millisecond {
			out[len(out)-1].End = span.End
			continue
		}
		if len(out) > 0 && out[len(out)-1].Name == span.Name {
			out[len(out)-1].End = span.End
			continue
		}
		out = append(out, span)
	}
	// Strip empty "N/X" gaps from the display slice while preserving exact start/end times of real chords.
	clean := out[:0]
	for _, span := range out {
		if span.Name != "" {
			clean = append(clean, span)
		}
	}
	return clean
}

func (t *beatTimeline) chordAt(at time.Duration) (chordFrame, bool) {
	if t == nil || len(t.chords) == 0 {
		return chordFrame{}, false
	}
	best := -1
	bestDist := 350 * time.Millisecond
	for i, c := range t.chords {
		if d := (c.at - at).Abs(); d < bestDist {
			best, bestDist = i, d
		}
	}
	if best < 0 {
		return chordFrame{}, false
	}
	return t.chords[best], true
}

// chordClosureScore scores how naturally looping from [end-beat, end) back to [start, start+beat) resolves harmonically.
func chordClosureScore(t *beatTimeline, start, end, beat time.Duration) float64 {
	if t == nil || len(t.chords) == 0 {
		return 0
	}
	tailChord, okEnd := t.chordAt(end - beat/2)
	headChord, okStart := t.chordAt(start + beat/2)
	if !okEnd || !okStart {
		return 0
	}
	if tailChord.chordID == chordNoneID && headChord.chordID == chordNoneID {
		return 0.65 // Pure percussive/unpitched groove loops cleanly.
	}
	rEnd, qEnd, ok1 := chordRootAndQuality(tailChord.chordID)
	rStart, qStart, ok2 := chordRootAndQuality(headChord.chordID)
	if !ok1 || !ok2 {
		return 0
	}
	conf := float64(min(tailChord.confidence, headChord.confidence))
	if rEnd == rStart && qEnd == qStart {
		return 0.90 * conf
	}
	if rEnd == rStart {
		return 0.55 * conf
	}
	step := (rStart - rEnd + 12) % 12
	// Authentic V->I (+5 semitones up to tonic), plagal IV->I (+7), bVII->I (+2), vi->I (+3), ii->V (+5).
	switch step {
	case 5, 7: // V->I or IV->I
		return 0.78 * conf
	case 2, 3, 9, 10: // modal cadence or relative/submediant smooth return
		return 0.45 * conf
	case 4, 8: // mediant smooth voice leading
		return 0.25 * conf
	case 1, 6, 11: // chromatic/tritone jolt when wrapping back
		return -0.85 * conf
	}
	return 0
}

// rotateChroma shifts a 12-bin pitch-class vector by delta semitones.
func rotateChroma(chroma [12]float64, delta int) [12]float64 {
	var out [12]float64
	for i, v := range chroma {
		out[(i+delta+12)%12] = v
	}
	return out
}

// harmonicPitchNudge returns -1 or +1 semitone when nudging outKey by 1 semitone turns a key clash into a match.
func harmonicPitchNudge(outKey, inKey musicalKey) int {
	if outKey == 0 || inKey == 0 || harmonicMatch(outKey, inKey) >= 1 {
		return 0
	}
	shiftKey := func(k musicalKey, delta int) musicalKey {
		mode := int(k-1) / 12
		root := (int(k-1)%12 + delta + 12) % 12
		return musicalKey(1 + mode*12 + root)
	}
	bestShift, bestScore := 0, 0
	for _, delta := range [...]int{-1, 1} {
		if m := harmonicMatch(shiftKey(outKey, delta), inKey); m > bestScore {
			bestShift, bestScore = delta, m
		}
	}
	return bestShift
}

type tonalFrame struct {
	at     time.Duration
	chroma [12]float64
}

// analyzeTones folds spectral peaks into pitch classes, keeping their timestamps for cue selection.
func analyzeTones(ctx context.Context, pcm []float32, rate int, start time.Duration) []tonalFrame {
	const size = 4096
	stride := max(1, rate/8000)
	span := size * stride
	hzPerBin := float64(rate) / float64(span)
	first, last := int(math.Ceil(55/hzPerBin)), int(2000/hzPerBin)
	window := make([]float64, size)
	for i := range window {
		window[i] = .5 - .5*math.Cos(2*math.Pi*float64(i)/(size-1))
	}
	spectrum := make([]complex128, size)
	magnitudes := make([]float64, last+2)
	var frames []tonalFrame
	for offset := 0; offset+span <= len(pcm)/2 && ctx.Err() == nil; offset += span / 2 {
		for i, weight := range window {
			var mono float64
			for j := range stride {
				k := 2 * (offset + i*stride + j)
				mono += float64(pcm[k]) + float64(pcm[k+1])
			}
			spectrum[i] = complex(mono*weight/float64(2*stride), 0)
		}
		fft(spectrum)
		var peak float64
		for k := first - 1; k <= last+1; k++ {
			magnitudes[k] = cmplx.Abs(spectrum[k])
			peak = max(peak, magnitudes[k])
		}
		if !(peak >= .05 && peak < math.Inf(1)) {
			continue
		}
		frame := tonalFrame{at: start + time.Duration(offset+span/2)*time.Second/time.Duration(rate)}
		var sum float64
		for k := first; k <= last; k++ {
			left, center, right := magnitudes[k-1], magnitudes[k], magnitudes[k+1]
			if center < .08*peak || center <= left || center <= right {
				continue
			}
			bin := float64(k) + .5*(left-right)/(left-2*center+right)
			midi := int(math.Round(69 + 12*math.Log2(bin*hzPerBin/440)))
			frame.chroma[midi%12] += center
			sum += center
		}
		if sum > 0 {
			for pitch := range frame.chroma {
				frame.chroma[pitch] /= sum
			}
			frames = append(frames, frame)
		}
	}
	return frames
}

// Keys are indexed from C. Zero means the excerpt did not give a clear result.
type musicalKey uint8

func (t *beatTimeline) keyBetween(start, end time.Duration) musicalKey {
	if len(t.chords) > 0 {
		var chroma [12]float64
		var weightSum float64
		for _, frame := range t.chords {
			if frame.at >= start && frame.at < end && frame.chordID < chordUnknownID && frame.confidence > 0.15 {
				w := float64(frame.confidence)
				for pitch, strength := range frame.chroma {
					chroma[pitch] += w * strength
				}
				weightSum += w
			}
		}
		if weightSum >= 0.8 {
			if k := estimateKey(chroma); k != 0 {
				return k
			}
		}
	}
	var chroma [12]float64
	count := 0
	for _, frame := range t.tones {
		if frame.at >= start && frame.at < end {
			for pitch, weight := range frame.chroma {
				chroma[pitch] += weight
			}
			count++
		}
	}
	if count < 2 {
		return 0
	}
	return estimateKey(chroma)
}

// estimateKey uses the Krumhansl–Schmuckler correlation across the 24 major/minor keys.
func estimateKey(chroma [12]float64) musicalKey {
	profiles := [2][12]float64{
		{6.35, 2.23, 3.48, 2.33, 4.38, 4.09, 2.52, 5.19, 2.39, 3.66, 2.29, 2.88},
		{6.33, 2.68, 3.52, 5.38, 2.60, 3.53, 2.54, 4.75, 3.98, 2.69, 3.34, 3.17},
	}
	center := func(p *[12]float64) float64 {
		var sum, squares float64
		for _, x := range p {
			sum += x
		}
		for i := range p {
			p[i] -= sum / 12
			squares += p[i] * p[i]
		}
		return math.Sqrt(squares)
	}
	norm := center(&chroma)
	if norm < 1e-9 {
		return 0
	}
	best, second := -1.0, -1.0
	var key musicalKey
	for mode, profile := range profiles {
		denominator := norm * center(&profile)
		for root := range 12 {
			var score float64
			for pitch, weight := range profile {
				score += weight * chroma[(root+pitch)%12]
			}
			score /= denominator
			if score > best {
				key, best, second = musicalKey(1+mode*12+root), score, best
			} else {
				second = max(second, score)
			}
		}
	}
	if best < .55 || best-second < .035 {
		return 0
	}
	return key
}

func harmonicMatch(out, in musicalKey) int {
	if out == 0 || in == 0 {
		return 0
	}
	if out == in {
		return 2
	}
	outRoot, inRoot := int(out-1)%12, int(in-1)%12
	distance := (inRoot - outRoot + 12) % 12
	if (out <= 12) == (in <= 12) {
		if distance == 5 || distance == 7 {
			return 1
		}
	} else if out <= 12 && distance == 9 || out > 12 && distance == 3 {
		return 1
	}
	return -1
}
