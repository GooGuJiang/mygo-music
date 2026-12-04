package player

import (
	"math"
	"time"
)

// segmentLoudnessDB returns mean RMS loudness in dB over [start, end) using the timeline's energy trace.
func segmentLoudnessDB(t *beatTimeline, start, end time.Duration) (float64, bool) {
	if t == nil || len(t.energy) == 0 || end <= start {
		return 0, false
	}
	lo := max(0, int((start-t.start)/automixFeatureStep))
	hi := min(len(t.energy), int((end-t.start)/automixFeatureStep))
	if hi <= lo {
		return 0, false
	}
	var sum float64
	for _, e := range t.energy[lo:hi] {
		sum += e.level
	}
	return 10 * math.Log10(max(sum/float64(hi-lo), 1e-10)), true
}

// segmentDecayDB returns how many dB the second half of [start, end) drops below the first half.
// Positive values indicate a decaying / fading-out segment.
func segmentDecayDB(t *beatTimeline, start, end time.Duration) float64 {
	mid := start + (end-start)/2
	first, ok1 := segmentLoudnessDB(t, start, mid)
	second, ok2 := segmentLoudnessDB(t, mid, end)
	if !ok1 || !ok2 {
		return 0
	}
	return first - second
}

// loudnessMatchGain returns a bounded linear gain factor (roughly -4 dB to +4 dB)
// to match incoming/outgoing transition levels without startling jumps.
func loudnessMatchGain(out, in *beatTimeline, outStart, outEnd, inStart, inEnd time.Duration) float64 {
	outDB, ok1 := segmentLoudnessDB(out, outStart, outEnd)
	inDB, ok2 := segmentLoudnessDB(in, inStart, inEnd)
	if !ok1 || !ok2 {
		return 1
	}
	diff := max(-4.0, min(4.0, outDB-inDB))
	return math.Pow(10, diff/20)
}

type stereoEchoLine struct {
	bufL, bufR []float32
	pos        int
	delayL     int
	delayR     int
	feedback   float32
	lpL, lpR   float64
	lpAlpha    float64
}

func newStereoEchoLine(rate int, beat time.Duration, feedback float32, cutoffHz float64) *stereoEchoLine {
	if beat <= 0 {
		beat = 500 * time.Millisecond
	}
	// Dotted-eighth / half-beat tempo-synced stereo echo (slightly offset L/R for width).
	dL := int(math.Round(min(550.0, max(160.0, float64(beat.Milliseconds())*0.75)) * float64(rate) / 1000.0))
	dR := int(math.Round(float64(dL) * 0.67))
	size := max(dL, dR) + 8
	alpha := 1 - math.Exp(-2*math.Pi*cutoffHz/float64(rate))
	return &stereoEchoLine{
		bufL:     make([]float32, size),
		bufR:     make([]float32, size),
		delayL:   max(1, dL),
		delayR:   max(1, dR),
		feedback: feedback,
		lpAlpha:  alpha,
	}
}

func (e *stereoEchoLine) process(inL, inR float32) (outL, outR float32) {
	n := len(e.bufL)
	rL := (e.pos - e.delayL + n) % n
	rR := (e.pos - e.delayR + n) % n
	tapL, tapR := e.bufL[rL], e.bufR[rR]
	// Gentle one-pole low-pass inside the feedback loop so repeats darken organically.
	e.lpL += e.lpAlpha * (float64(tapL) - e.lpL)
	e.lpR += e.lpAlpha * (float64(tapR) - e.lpR)
	fbL := float32(e.lpL) * e.feedback
	fbR := float32(e.lpR) * e.feedback
	// Cross-coupled ping-pong write.
	e.bufL[e.pos] = inL + fbR
	e.bufR[e.pos] = inR + fbL
	e.pos = (e.pos + 1) % n
	return float32(e.lpL), float32(e.lpR)
}

type automixEchoCut struct {
	pivot   time.Duration // outgoing downbeat where echo-out engages
	cue     time.Duration // incoming downbeat
	beat    time.Duration // outgoing beat duration for delay sync
	overlap time.Duration // echo tail duration (1.6s .. 2.8s)
	score   float64
}

// planAutomixEchoOut plans a tempo-synced DJ echo-out transition for large BPM jumps or severe key clashes.
func planAutomixEchoOut(out, in *beatTimeline, end, position time.Duration) automixEchoCut {
	if out == nil || in == nil {
		return automixEchoCut{}
	}
	from, to := automixDownbeats(out), automixDownbeats(in)
	if len(from) < 2 || len(to) < 2 {
		return automixEchoCut{}
	}
	effectiveEnd := end
	if out.structure != nil && out.structure.fadeOutStart > 6*time.Second {
		effectiveEnd = min(end, out.structure.fadeOutStart)
	} else if out.structure != nil && out.structure.silenceStart > 6*time.Second {
		effectiveEnd = min(end, out.structure.silenceStart)
	}
	outPhrases, inPhrases := out.phraseScores(from), in.phraseScores(to)
	best := automixEchoCut{}
	bestScore := math.Inf(-1)

	for j := 0; j+1 < len(to); j++ {
		bar := in.events[to[j] : to[j+1]+1]
		cue := bar[0].at
		if cue > 16*time.Second {
			break
		}
		if !reliableAutomixGrid(bar) {
			continue
		}
		inBeat := (bar[len(bar)-1].at - cue) / time.Duration(len(bar)-1)
		inPhrase := inPhrases[j]
		if in.structure != nil {
			inPhrase += 0.9 * in.structure.boundaryScore(cue)
			if cls, prob := in.structure.sectionAt(cue); cls == sectionSilence && prob > 0.6 {
				continue
			}
		}
		for i := 1; i < len(from); i++ {
			old := out.events[from[i-1] : from[i]+1]
			pivot := old[len(old)-1].at
			if pivot <= position+automixLoopDecodeLead+time.Second || !reliableAutomixGrid(old) {
				continue
			}
			// Exit near or slightly before effectiveEnd (never deep inside a fade-out).
			if pivot > effectiveEnd+time.Second || effectiveEnd-pivot > 12*time.Second {
				continue
			}
			outBeat := (pivot - old[0].at) / time.Duration(len(old)-1)
			tail := min(2600*time.Millisecond, max(1600*time.Millisecond, 4*outBeat))
			if pivot+tail > end+200*time.Millisecond {
				tail = max(1200*time.Millisecond, end-pivot)
			}
			if pivot+tail > end {
				continue
			}
			// Prefer exiting on a clear structural boundary with low trailing decay.
			decay := max(0, segmentDecayDB(out, old[0].at, pivot))
			if decay > 3.5 {
				continue
			}
			structBonus := 0.0
			if out.structure != nil {
				structBonus += 0.9 * out.structure.boundaryScore(pivot)
				if cls, _ := out.structure.sectionAt(old[0].at); cls == sectionChorus || cls == sectionInst {
					structBonus += 0.25
				}
			}
			// Avoid cutting right in the middle of sustained outgoing vocals if stem info exists.
			vocalPen := 0.0
			if len(out.stems) > 0 {
				v := out.stemAt(pivot - 100*time.Millisecond).vocal
				if v > 0.55 && out.stemAt(pivot+100*time.Millisecond).vocal > 0.55 {
					vocalPen = 0.85
				}
			}
			// Prefer when BPMs are genuinely far apart (or keys clash) so beatmatch remains preferred for close tempos.
			bpmGapBonus := 0.0
			if !automixLoopCanStretch(outBeat, inBeat) {
				bpmGapBonus = 0.35
			}
			score := 0.5*outPhrases[i] + 0.65*inPhrase + structBonus + bpmGapBonus -
				0.20*decay - vocalPen - 0.06*((effectiveEnd-pivot).Abs().Seconds()+cue.Seconds())
			if score > bestScore {
				bestScore = score
				best = automixEchoCut{pivot: pivot, cue: cue, beat: outBeat, overlap: tail, score: score}
			}
		}
	}
	return best
}

// renderAutomixEchoOut pre-renders a clean DJ echo-out on the outgoing separated stems:
// drums & bass drop cleanly at pivot while vocals & accompaniment ring out in a tempo-synced stereo echo.
func renderAutomixEchoOut(c automixEchoCut, s automixStemSource) *automixLoopAudio {
	if c.pivot <= 0 || c.overlap <= 0 {
		return nil
	}
	frameAt := func(at time.Duration) int {
		return int(math.Round((at - s.timeline.start).Seconds() * float64(s.rate)))
	}
	lead := min(750*time.Millisecond, max(300*time.Millisecond, c.beat))
	beginAt := max(s.timeline.start, c.pivot-lead)
	endAt := c.pivot + c.overlap
	begin, finish := frameAt(beginAt), frameAt(endAt)
	pivotFrame := frameAt(c.pivot)
	if begin < s.first || finish > min(s.first+len(s.split), len(s.dry)/2) || finish <= begin || pivotFrame <= begin {
		return nil
	}
	a := &automixLoopAudio{
		first:  int64(s.timeline.start)*int64(s.rate)/int64(time.Second) + int64(begin),
		rate:   s.rate,
		frames: make([][2 * demucsStemCount]float32, finish-begin),
	}
	read := func(at, stem, ch int) float32 {
		x := s.split[at-s.first]
		if stem < demucsOther {
			return x[2*stem+ch]
		}
		return s.dry[2*at+ch] - x[ch] - x[2+ch] - x[4+ch]
	}
	echo := newStereoEchoLine(s.rate, c.beat, 0.46, 2000)
	sendWindow := max(1, int(min(c.beat, 460*time.Millisecond).Seconds()*float64(s.rate)))
	sendStart := max(begin, pivotFrame-sendWindow)

	for i := begin; i < finish; i++ {
		at := beginAt + time.Duration(i-begin)*time.Second/time.Duration(s.rate)
		// Dry stem envelopes: smooth musical release around pivot so drums/bass never snap abruptly.
		dryGain := [demucsStemCount]float32{
			1 - nativeRamp(at, c.pivot-120*time.Millisecond, c.pivot+140*time.Millisecond),
			1 - nativeRamp(at, c.pivot-90*time.Millisecond, c.pivot+60*time.Millisecond),
			1 - nativeRamp(at, c.pivot-180*time.Millisecond, c.pivot+80*time.Millisecond),
			1 - nativeRamp(at, c.pivot-140*time.Millisecond, c.pivot+240*time.Millisecond),
		}
		// Feed the last beat of vocals + accompaniment smoothly into the echo line up to pivot.
		var sendL, sendR float32
		if i >= sendStart && i < pivotFrame+s.rate/20 {
			sendEnv := float32(automixRampProgress(int64(i), int64(sendStart), int64(sendStart+sendWindow/2))) *
				(1 - float32(automixRampProgress(int64(i), int64(pivotFrame-s.rate/40), int64(pivotFrame+s.rate/20))))
			sendL = sendEnv * (0.65*read(i, demucsVocals, 0) + 0.72*read(i, demucsOther, 0))
			sendR = sendEnv * (0.65*read(i, demucsVocals, 1) + 0.72*read(i, demucsOther, 1))
		}
		wetL, wetR := echo.process(sendL, sendR)
		// Smoothly crossfade the wet echo in as dry stems recede (never a hard step-gate burst!),
		// then dissolve organically to silence by endAt.
		wetIn := nativeRamp(at, c.pivot-110*time.Millisecond, c.pivot+100*time.Millisecond)
		wetOut := 1 - nativeRamp(at, c.pivot+c.overlap/2, endAt)
		wetGain := float32(0.56) * wetIn * wetOut

		dst := &a.frames[i-begin]
		for stem := range demucsStemCount {
			g := dryGain[stem]
			if g > 0 {
				dst[2*stem] = g * read(i, stem, 0)
				dst[2*stem+1] = g * read(i, stem, 1)
			}
		}
		if wetGain > 0 {
			dst[2*demucsOther] += wetGain * wetL
			dst[2*demucsOther+1] += wetGain * wetR
		}
	}
	return a
}
