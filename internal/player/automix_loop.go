package player

import (
	"math"
	"time"
)

const (
	automixLoopMax        = 10 * time.Second // allow up to 4-bar musical groove loops
	automixLoopTail       = 320 * time.Millisecond
	automixLoopSeam       = 24 * time.Millisecond // equal-power micro-crossfade at loop wrap
	automixLoopDecodeLead = 1500 * time.Millisecond
)

type automixLoopCut struct {
	start, end time.Duration // downbeat-to-downbeat steady groove excerpt, strictly before fadeOutStart
	voice      time.Duration // vocal fade/echo clear window before the repeat
	cue        time.Duration // incoming downbeat
	beat       time.Duration
	overlap    time.Duration // duration over which incoming track blends over the loop
	bars       int
	repeats    int // number of loop repeats before fading completely out (>= 1)
	score      float64
}

func (c automixLoopCut) span() time.Duration { return c.end - c.start }

// target returns the outgoing timeline position where the incoming track starts overlapping.
// For standalone loops, incoming starts after the first clean groove repeat (or immediately on
// multi-bar loops) so the loop dissolves into the incoming track over c.overlap instead of snapping.
func (c automixLoopCut) target() time.Duration {
	if c.overlap > 0 {
		// Begin fading in the incoming track one bar into the loop (or right at c.end for 4-bar loops).
		lead := c.span()
		if c.bars >= 2 {
			lead = min(c.span()/2, 2500*time.Millisecond)
		}
		return c.end + lead
	}
	return c.end + (c.end - c.start)
}

func (c automixLoopCut) effectiveOverlap() time.Duration {
	if c.overlap > 0 {
		return c.overlap
	}
	return automixLoopTail
}

// effectiveOutroEnd returns the latest safe musical timestamp before a track's fade-out or silence.
func effectiveOutroEnd(out *beatTimeline, end time.Duration) time.Duration {
	if out == nil {
		return end
	}
	if out.structure != nil {
		if out.structure.fadeOutStart > 6*time.Second {
			return min(end, out.structure.fadeOutStart)
		}
		if out.structure.silenceStart > 6*time.Second {
			return min(end, out.structure.silenceStart)
		}
	}
	if len(out.energy) >= 20 {
		if fadeStart, silStart := detectFadeOut(end, out.energy, out.start, out.structure); fadeStart > 6*time.Second {
			return min(end, fadeStart)
		} else if silStart > 6*time.Second && silStart < end {
			return min(end, silStart)
		}
	}
	return end
}

func automixLoopCandidates(out *beatTimeline, end time.Duration) []automixLoopCut {
	from := automixDownbeats(out)
	effectiveEnd := effectiveOutroEnd(out, end)
	// Allow looking further back when a song has a long fade-out so we grab the steady groove BEFORE it.
	maxTail := automixOverlap
	if effectiveEnd < end {
		maxTail = 8 * time.Second
	}
	var candidates []automixLoopCut
	for i := 0; i+1 < len(from); i++ {
		for _, bars := range [...]int{1, 2, 4} {
			if i+bars >= len(from) {
				continue
			}
			old := out.events[from[i] : from[i+bars]+1]
			start, seam := old[0].at, old[len(old)-1].at
			span := seam - start
			if span > automixLoopMax || !reliableAutomixGrid(old) {
				continue
			}
			// Hard anti-fade-out guard: NEVER pick a loop that crosses into the song's fade-out tail.
			if seam > effectiveEnd+200*time.Millisecond {
				continue
			}
			// Must leave enough decoded audio remaining in the stream for playback to sustain the loop.
			tail := end - (seam + span + automixLoopTail)
			if tail < 180*time.Millisecond {
				continue
			}
			// Avoid looping way too early in the song when there is no fade-out.
			if effectiveEnd-(seam+span+automixLoopTail) > maxTail {
				continue
			}
			// Reject loops whose internal energy is actively decaying (> 2.2 dB drop across the loop).
			if decay := segmentDecayDB(out, start, seam); decay > 2.2 {
				continue
			}
			// Reject loops landing inside LinkSeg silence.
			if out.structure != nil {
				if cls, prob := out.structure.sectionAt(start + span/2); cls == sectionSilence && prob >= 0.55 {
					continue
				}
			}
			beat := span / time.Duration(len(old)-1)
			if (old[1].at - start - (seam - old[len(old)-2].at)).Abs() > beat/5 {
				continue
			}
			candidates = append(candidates, automixLoopCut{
				start: start,
				end:   seam,
				voice: min(beat, 650*time.Millisecond),
				beat:  beat,
				bars:  bars,
			})
		}
	}
	return candidates
}

// planAutomixLoop selects an anti-fade-out, self-similar, harmonically closed loop when
// direct beatmatching requires an excessive tempo change or the outgoing ending fades out quickly.
func planAutomixLoop(out, in *beatTimeline, end time.Duration) automixLoopCut {
	loops, to := automixLoopCandidates(out, end), automixDownbeats(in)
	if len(loops) == 0 || len(to) < 2 {
		return automixLoopCut{}
	}
	effectiveEnd := effectiveOutroEnd(out, end)
	inPhrases := in.phraseScores(to)
	maxCue := 6 * time.Second
	if in.structure != nil && in.structure.introEnd > 2*time.Second {
		maxCue = min(18*time.Second, in.structure.introEnd+6*time.Second)
	}
	var best automixLoopCut
	bestScore := math.Inf(-1)
	for j := 0; j+1 < len(to); j++ {
		nextBar := in.events[to[j] : to[j+1]+1]
		cue := nextBar[0].at
		if cue > maxCue {
			break
		}
		if !reliableAutomixGrid(nextBar) {
			continue
		}
		if in.structure != nil {
			if cls, prob := in.structure.sectionAt(cue); cls == sectionSilence && prob > 0.6 {
				continue
			}
		}
		inBeat := (nextBar[len(nextBar)-1].at - cue) / time.Duration(len(nextBar)-1)
		entry, ok := automixLoopFeatures(in, cue, cue+min(2*inBeat, time.Second))
		if !ok || cue > 0 && in.stemAt(cue-100*time.Millisecond).vocal > .55 && in.stemAt(cue).vocal > .55 {
			continue
		}
		inBoundary := inPhrases[j]
		if in.structure != nil {
			inBoundary += 0.85 * in.structure.boundaryScore(cue)
		}
		for _, loop := range loops {
			start, seam, outBeat := loop.start, loop.end, loop.beat
			if automixLoopCanStretch(outBeat, inBeat) {
				continue
			}
			body, bodyOK := automixLoopFeatures(out, start, seam)
			if !bodyOK || body.vocal > .38 || body.power[demucsDrums] < .00015 {
				continue
			}
			// Use ChordNet/neural key if available, falling back to stem chroma.
			outKey := out.keyBetween(start, seam)
			if outKey == 0 {
				outKey = estimateKey(body.chroma)
			}
			inKey := in.keyBetween(cue, cue+min(4*inBeat, 4*time.Second))
			if inKey == 0 {
				inKey = estimateKey(entry.chroma)
			}
			key := harmonicMatch(outKey, inKey)
			clash := backingClash(body, entry, key)
			if body.chroma == [12]float64{} || entry.chroma == [12]float64{} || key < 0 || clash > .58 || key == 0 && clash > .32 {
				continue
			}
			// Compare drum & harmonic continuity right across the wrap seam (end -> start).
			before, _ := automixLoopFeatures(out, seam-outBeat, seam)
			after, _ := automixLoopFeatures(out, start, start+outBeat)
			drumJump := math.Abs(math.Log((before.power[demucsDrums] + .00015) / (after.power[demucsDrums] + .00015)))
			if drumJump > 1.5 {
				continue
			}
			// 4-dimensional musical loop quality:
			// 1. Flatness (no fade-out decay)
			decayPenalty := 0.25 * math.Abs(segmentDecayDB(out, start, seam))
			// 2. LinkSeg self-similarity & structural affinity (apred)
			affinityBonus := 0.0
			if out.structure != nil {
				affinityBonus = 1.15*out.structure.loopAffinity(start, seam) + 0.40*out.structure.boundaryScore(seam)
				if cls, _ := out.structure.sectionAt(start + loop.span()/2); cls == sectionInst || cls == sectionChorus {
					affinityBonus += 0.20
				}
			}
			// 3. ChordNet harmonic closure (end chord resolving cleanly back to start chord)
			closureBonus := 0.80 * chordClosureScore(out, start, seam, outBeat)
			// 4. Prefer 2-bar or 4-bar phrases when structure or chord models confirm multi-bar groove continuity.
			barBonus := 0.0
			if out.structure != nil || len(out.chords) > 0 {
				if loop.bars == 2 {
					barBonus = 0.14
				} else if loop.bars == 4 {
					barBonus = 0.10
				}
			}
			// Choose a musical overlap duration (1.6s .. 3.6s) bounded by remaining track audio
			// when structure/fade-out headroom allows, otherwise preserve tight tail compatibility.
			if effectiveEnd < end || end-(seam+loop.span()) > 2500*time.Millisecond {
				overlap := min(3600*time.Millisecond, max(1600*time.Millisecond, min(loop.span(), 4*inBeat)))
				loop.overlap = overlap
				if loop.target()+overlap > end {
					loop.overlap = max(automixLoopTail, end-loop.target())
				}
			}
			if loop.target()+loop.effectiveOverlap() > end {
				continue
			}
			loop.repeats = max(1, int(math.Ceil(float64(loop.target()+loop.effectiveOverlap()-seam)/float64(loop.span()))))
			distToExit := (effectiveEnd - (seam + loop.span() + automixLoopTail)).Abs().Seconds()
			score := .28*float64(key) - clash - body.vocal - .22*drumJump -
				.28*backingClash(before, after, key) + .75*inBoundary +
				affinityBonus + closureBonus + barBonus - decayPenalty - .10*(distToExit+cue.Seconds()) - .08*float64(loop.bars-1)
			if score > bestScore {
				loop.cue = cue
				loop.score = score
				best, bestScore = loop, score
			}
		}
	}
	return best
}

func automixLoopCanStretch(out, in time.Duration) bool {
	ratio := float64(out) / float64(in)
	for _, speed := range [...]float64{ratio, ratio / 2, 2 * ratio} {
		if speed >= automixMinSpeed && speed <= automixMaxSpeed {
			return true
		}
	}
	return false
}

func automixLoopFeatures(t *beatTimeline, start, end time.Duration) (automixStem, bool) {
	var avg automixStem
	var count, tonal float64
	for at := start; at < end; at += automixFeatureStep {
		stem := t.stemAt(at)
		if !stem.known {
			return avg, false
		}
		avg.vocal += stem.vocal
		for i, power := range stem.power {
			avg.power[i] += power
		}
		if stem.chroma != [12]float64{} {
			for i, strength := range stem.chroma {
				avg.chroma[i] += strength
			}
			tonal++
		}
		count++
	}
	for i := range avg.chroma {
		avg.chroma[i] /= max(1, tonal)
	}
	for i := range avg.power {
		avg.power[i] /= max(1, count)
	}
	avg.vocal /= max(1, count)
	return avg, count > 0
}

type automixLoopAudio struct {
	cut    automixLoopCut
	first  int64
	rate   int
	resume bool
	frames [][2 * demucsStemCount]float32
}

type automixStemSource struct {
	timeline    *beatTimeline
	rate, first int
	dry         []float32
	split       [][2 * demucsOther]float32
}

// render pre-mixes separated stems over [from, end). When a loop cut is active (c.end > c.start),
// playback wraps cleanly inside [c.start, c.end) with an equal-power seam crossfade and NEVER
// resumes into a decaying outro fade-out tail after the first repeat.
func (s automixStemSource) render(from, end time.Duration, c automixLoopCut, resume bool, filter automixLowpassTail, gainsAt func(time.Duration) [demucsStemCount]float32) *automixLoopAudio {
	frameAt := func(at time.Duration) int {
		return int(math.Round((at - s.timeline.start).Seconds() * float64(s.rate)))
	}
	begin, finish := frameAt(from), frameAt(end)
	start, seam, length, first, limit := 0, finish, 0, begin, finish
	edge := max(1, s.rate*int(automixLoopSeam/time.Millisecond)/1000)
	if c.end > c.start {
		start, seam = frameAt(c.start), frameAt(c.end)
		length = seam - start
		edge = min(edge, max(1, length/8))
		first = min(begin, start)
		// Only source samples up to seam are needed because wrapped playback stays strictly inside [start, seam).
		limit = max(seam, min(finish, seam))
		if length <= edge || finish <= seam {
			return nil
		}
	}
	if first < s.first || limit > min(s.first+len(s.split), len(s.dry)/2) || finish <= begin {
		return nil
	}
	a := &automixLoopAudio{
		cut:    c,
		first:  int64(s.timeline.start)*int64(s.rate)/int64(time.Second) + int64(begin),
		rate:   s.rate,
		resume: resume,
		frames: make([][2 * demucsStemCount]float32, finish-begin),
	}
	read := func(at, stem, ch int) float32 {
		x := s.split[at-s.first]
		if stem < demucsOther {
			return x[2*stem+ch]
		}
		return s.dry[2*at+ch] - x[ch] - x[2+ch] - x[4+ch]
	}

	// Optional tiny linear loudness-tilt flattening across the loop so head & tail match seamlessly.
	var tiltRatio float64 = 1.0
	if length > 0 && s.timeline != nil && len(s.timeline.energy) > 0 {
		if decay := segmentDecayDB(s.timeline, c.start, c.end); math.Abs(decay) > 0.35 && math.Abs(decay) <= 2.2 {
			tiltRatio = math.Pow(10, decay/20)
		}
	}

	var bass, backing stereoBiquad
	if filter.at != 0 {
		bass.lowpass(s.rate, 200)
		backing.lowpass(s.rate, 520)
	}
	for i := begin; i < finish; i++ {
		at := from + time.Duration(i-begin)*time.Second/time.Duration(s.rate)
		gains := gainsAt(at)
		var backingWet, bassExtra float32
		if filter.at != 0 {
			backingWet = nativeRamp(at, filter.at-140*time.Millisecond, filter.at+25*time.Millisecond)
			if filter.bassGain > 0 {
				hold := filter.bassGain * nativeRamp(at, filter.at-125*time.Millisecond, filter.at-35*time.Millisecond) * (1 - nativeRamp(at, filter.at, filter.bassEnd))
				bassExtra = max(0, hold-gains[demucsBass])
			}
		}
		source := i
		wrapBlend := 0.0
		wrapAlt := 0
		levelComp := float32(1.0)
		if length != 0 && i >= seam {
			offset := (i - seam) % length
			source = start + offset
			// Smooth equal-power crossfade across the loop wrap boundary (last edge frames -> first edge frames).
			if offset < edge {
				wrapBlend = float64(offset) / float64(edge)
				wrapAlt = seam - edge + offset
			}
			if tiltRatio != 1.0 {
				pos := float64(offset) / float64(length)
				levelComp = float32(1.0 + (tiltRatio-1.0)*pos)
			}
		} else if length != 0 && i >= seam-edge && i < seam {
			// Anticipate the first wrap cleanly right before seam.
			wrapBlend = 0.0
		}
		for stem, gain := range gains {
			if gain == 0 && !(stem == demucsBass && bassExtra > 0) {
				continue
			}
			for ch := range 2 {
				sample := read(source, stem, ch)
				if length != 0 && i >= seam && wrapAlt > 0 {
					// Equal-power cos/sin crossfade avoids amplitude dip at the wrap seam.
					prev := read(wrapAlt, stem, ch)
					theta := 0.5 * math.Pi * wrapBlend
					sample = float32(math.Cos(theta))*prev + float32(math.Sin(theta))*sample
				}
				sample *= levelComp
				mixed := gain * sample
				if filter.at != 0 {
					switch stem {
					case demucsBass:
						mixed += bassExtra * float32(bass.sample(ch, float64(sample)))
					case demucsOther:
						low := float32(backing.sample(ch, float64(sample)))
						mixed += gain * backingWet * (low - sample)
					}
				}
				a.frames[i-begin][stem*2+ch] = mixed
			}
		}
	}
	return a
}

// renderAutomixLoop renders a clean, anti-fade-out instrumental loop with vocal echo-clear
// and progressive stem/filter dissolve across the full incoming overlap.
func renderAutomixLoop(c automixLoopCut, t *beatTimeline, rate, first int, dry []float32, split [][2 * demucsOther]float32) *automixLoopAudio {
	s := automixStemSource{t, rate, first, dry, split}
	begin, pivot := c.end-c.voice, c.target()
	overlap := c.effectiveOverlap()
	endAt := pivot + overlap
	// Progressive low-pass filter sweep on the outgoing accompaniment during the dissolve.
	var filter automixLowpassTail
	if overlap >= time.Second {
		filter = automixLowpassTail{at: pivot + overlap/3}
	}
	audio := s.render(begin, endAt, c, false, filter, func(at time.Duration) [demucsStemCount]float32 {
		if overlap <= automixLoopTail {
			return [demucsStemCount]float32{
				1 - nativeRamp(at, begin, c.end-automixLoopSeam/2),
				1 - nativeRamp(at, pivot-75*time.Millisecond, pivot),
				1 - nativeRamp(at, pivot-240*time.Millisecond, pivot),
				(1 - .72*nativeRamp(at, pivot-100*time.Millisecond, pivot)) * (1 - nativeRamp(at, pivot, endAt)),
			}
		}
		drumEnd := pivot + min(overlap/2, 450*time.Millisecond)
		bassEnd := pivot + min(overlap*2/3, 650*time.Millisecond)
		return [demucsStemCount]float32{
			1 - nativeRamp(at, begin, c.end-automixLoopSeam/2),
			1 - nativeRamp(at, pivot-75*time.Millisecond, drumEnd),
			1 - nativeRamp(at, pivot-240*time.Millisecond, bassEnd),
			(1 - .55*nativeRamp(at, pivot-120*time.Millisecond, pivot+overlap/3)) * (1 - nativeRamp(at, pivot+overlap/4, endAt)),
		}
	})
	if audio == nil {
		return nil
	}
	// Apply a subtle tempo-synced echo tail to the outgoing vocal stem right before c.end
	// so the singer's last word dissolves cleanly into the instrumental loop instead of cutting dry.
	if c.voice > 0 && overlap >= time.Second {
		echo := newStereoEchoLine(rate, c.beat, 0.40, 2400)
		seamFrame := int(math.Round((c.end - begin).Seconds() * float64(rate)))
		tailFrames := min(len(audio.frames)-seamFrame, int(1.4*float64(rate)))
		sendStart := max(0, seamFrame-int(min(c.voice, 450*time.Millisecond).Seconds()*float64(rate)))
		for i := sendStart; i < min(len(audio.frames), seamFrame+tailFrames); i++ {
			var inL, inR float32
			if i < seamFrame {
				inL = audio.frames[i][2*demucsVocals]
				inR = audio.frames[i][2*demucsVocals+1]
			}
			wetL, wetR := echo.process(inL, inR)
			if i >= seamFrame {
				fade := float32(1 - automixRampProgress(int64(i-seamFrame), int64(tailFrames/2), int64(tailFrames)))
				audio.frames[i][2*demucsVocals] += 0.45 * fade * wetL
				audio.frames[i][2*demucsVocals+1] += 0.45 * fade * wetR
			}
		}
	}
	return audio
}

// Supply the pre-separated repeat before the ordinary Dolby processing path.
func (a *automixLoopAudio) apply(stereo, bed, weights []float32, first int64, gains demucsGains) {
	edge := max(1, a.rate*20/1000)
	for i := int(max(0, a.first-first)); i < len(stereo)/2; i++ {
		at := int(first-a.first) + i
		blend := float32(automixRampProgress(int64(at), 0, int64(edge)))
		if a.resume {
			if at >= len(a.frames) {
				break
			}
			blend = float32(automixRampProgress(int64(len(a.frames)-at), 0, int64(edge)))
		}
		var mix [2]float32
		if at < len(a.frames) {
			for stem, gain := range gains {
				for ch := range mix {
					mix[ch] += (1 + gain) * a.frames[at][2*stem+ch]
				}
			}
		}
		for ch, sample := range mix {
			stereo[2*i+ch] += blend * (sample - stereo[2*i+ch])
		}
		if len(bed) != 0 {
			row := bed[i*atmosPCMChannels : (i+1)*atmosPCMChannels]
			for ch := range row {
				row[ch] *= 1 - blend
			}
			row[0] += blend * mix[0]
			row[1] += blend * mix[1]
			weights[i] *= 1 - blend
		}
	}
}
