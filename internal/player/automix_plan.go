package player

import (
	"math"
	"time"
)

func automixDownbeats(t *beatTimeline) []int {
	var downbeats []int
	for i, beat := range t.events {
		if beat.bar {
			downbeats = append(downbeats, i)
		}
	}
	return downbeats
}

// matchBars ranks complete downbeat-to-downbeat overlaps, retaining pyCrossfade's measured stretch for each matched group.
func matchBars(out, in *beatTimeline, end, position time.Duration) automixPlan {
	return matchBarsWithOptions(out, in, end, position, false)
}

func matchBarsWithOptions(out, in *beatTimeline, end, position time.Duration, allowPitchShift bool) automixPlan {
	if out == nil || in == nil {
		return automixPlan{}
	}
	effectiveEnd := effectiveOutroEnd(out, end)
	if out.end+100*time.Millisecond < effectiveEnd {
		return automixPlan{}
	}
	from, to := automixDownbeats(out), automixDownbeats(in)
	outPhrases, inPhrases := out.phraseScores(from), in.phraseScores(to)
	maxCue := 6 * time.Second
	if in.structure != nil && in.structure.introEnd > 2*time.Second {
		maxCue = min(18*time.Second, in.structure.introEnd+6*time.Second)
	}
	best, bestScore := automixPlan{}, math.Inf(-1)
	for _, meter := range [...][2]int{{1, 1}, {1, 2}, {2, 1}} {
		a, b := meter[0], meter[1]
		maxGroups := min(automixBars/max(a, b), (len(from)-1)/a, (len(to)-1)/b)
		for count := maxGroups; count > 0; count-- {
			for i := len(from) - a*count - 1; i >= 0; i-- {
				target := out.events[from[i]].at
				if target <= position+automixLead+automixAhead+80*time.Millisecond {
					break
				}
				outEnd := out.events[from[i+a*count]].at
				tail := effectiveEnd - outEnd
				minTail, maxTail := -1500*time.Millisecond, 6*time.Second
				if count*max(a, b) >= 4 {
					// Long DJ phrase blends (4–16 bars) can ride slightly into a gentle outro fade
					// or exit cleanly on a major chorus->outro boundary.
					minTail, maxTail = -3500*time.Millisecond, 8*time.Second
				}
				if tail < minTail || tail > maxTail || outEnd > end {
					continue
				}
				outKey := out.keyBetween(target, outEnd)
				for j := 0; j+b*count < len(to); j++ {
					cue := in.events[to[j]].at
					if cue > maxCue {
						break
					}
					if in.structure != nil {
						if cls, prob := in.structure.sectionAt(cue); cls == sectionSilence && prob > 0.65 {
							continue
						}
					}
					inEnd := in.events[to[j+b*count]].at
					inKey := in.keyBetween(cue, inEnd)
					key := harmonicMatch(outKey, inKey)
					pitchNudge := 0
					if allowPitchShift && key < 0 {
						if nudge := harmonicPitchNudge(outKey, inKey); nudge != 0 {
							// Never pitch-shift exposed outgoing vocals; only nudge clean instrumental outros.
							maxOutVocal := 0.0
							hasKnownStems := false
							for at := target; at < outEnd; at += automixFeatureStep {
								if st := out.stemAt(at); st.known {
									hasKnownStems = true
									maxOutVocal = max(maxOutVocal, st.vocal)
								}
							}
							if hasKnownStems && maxOutVocal < 0.28 {
								pitchNudge = nudge
								key = 1 // Nudged by ±1 semitone into harmonic compatibility.
							}
						}
					}
					longKeyClash := key < 0 && count*max(a, b) > 2
					if longKeyClash && (len(out.stems) == 0 || len(in.stems) == 0) {
						continue
					}
					plan := automixPlan{mode: AutomixModeBeatmatch, cue: cue, target: target, overlap: inEnd - cue, inBars: b * count, pitchSemitones: pitchNudge}
					var rhythm float64
					for k := range count {
						old := out.events[from[i+a*k] : from[i+a*(k+1)]+1]
						new := in.events[to[j+b*k] : to[j+b*(k+1)]+1]
						bar, fit, ok := fitAutomixBar(out, in, old, new, a, b)
						if !ok {
							break
						}
						if k > 0 {
							jump := math.Abs(math.Log(bar.speed / plan.bars[k-1].lastSpeed()))
							if jump > .09 {
								break
							}
							fit -= jump
						}
						plan.bars[k], plan.count = bar, k+1
						plan.beats += bar.inBeats
						rhythm += fit
					}
					if plan.count != count {
						continue
					}
					speed := plan.bars[0].speed
					// The smoothstep reaches its fastest change at the midpoint. Reserve that headroom before loading the next track.
					span := time.Duration(1.5 * math.Abs(math.Log(speed)) * max(1, speed) / automixMaxTempoSlope * float64(time.Second))
					if pitchNudge != 0 {
						span = max(span, 900*time.Millisecond)
					}
					plan.rampStart = target - automixRampLead - span
					if speed == 1 && pitchNudge == 0 {
						plan.rampStart = target - automixLead
					}
					earliest := position + automixAhead + 80*time.Millisecond
					if plan.rampStart < earliest {
						continue
					}
					phrase := .55*(outPhrases[i]+inPhrases[j]) + 1.2*(outPhrases[i+a*count]+inPhrases[j+b*count])
					// Reward LinkSeg structural phrase alignment (e.g., exiting at chorus->outro, entering at intro/verse).
					if out.structure != nil {
						phrase += .55*out.structure.boundaryScore(target) + .75*out.structure.boundaryScore(outEnd)
					}
					if in.structure != nil {
						phrase += .55*in.structure.boundaryScore(cue) + .75*in.structure.boundaryScore(inEnd)
					}
					score := automixPhraseLengthScore(count, max(a, b)) + .45*float64(key) + phrase + rhythm/float64(count) - .055*(cue+tail.Abs()).Seconds()
					if pitchNudge != 0 {
						score -= 0.12 // Slight preference for naturally matched keys over ±1 semitone nudge.
					}
					stemCost, blendable := automixStemClash(out, in, &plan, key)
					if longKeyClash && !blendable {
						continue
					}
					score -= stemCost
					if score > bestScore {
						plan.score = score
						best, bestScore = plan, score
					}
				}
			}
		}
	}
	if best.count > 0 {
		best.stems = planAutomixStems(out, in, &best)
	}
	return best
}

func reliableAutomixGrid(beats []beatEvent) bool {
	count := len(beats) - 1
	if count < 2 || count > 16 {
		return false
	}
	mean := (beats[count].at - beats[0].at) / time.Duration(count)
	if mean < 150*time.Millisecond || mean > 1500*time.Millisecond {
		return false
	}
	for i := 1; i <= count; i++ {
		gap := beats[i].at - beats[i-1].at
		if gap < max(125*time.Millisecond, mean*55/100) || gap > mean*160/100 {
			return false
		}
	}
	return true
}

func fitAutomixBar(out, in *beatTimeline, old, new []beatEvent, outStride, inStride int) (automixBar, float64, bool) {
	a, b := len(old)-1, len(new)-1
	if a*inStride != b*outStride || !reliableAutomixGrid(old) || !reliableAutomixGrid(new) {
		return automixBar{}, 0, false
	}
	from, to := old[0].at, new[0].at
	outLen, inLen := old[a].at-from, new[b].at-to
	speed := float64(outLen) / float64(inLen)
	if inLen < 750*time.Millisecond || inLen > 6*time.Second || speed < automixMinSpeed || speed > automixMaxSpeed {
		return automixBar{}, 0, false
	}
	pulses := a / outStride
	if pulses < 2 || a%outStride != 0 || b%inStride != 0 {
		return automixBar{}, 0, false
	}
	bar := automixBar{out: outLen, in: inLen, speed: speed, beats: a, inBeats: b}
	if outStride != inStride {
		fast := new
		if outStride == 2 {
			fast = old
		}
		// The extra downbeat in a doubled grid must land on a real beat in the other track.
		mid := 0
		for i := 1; i < len(fast)-1; i++ {
			if fast[i].bar {
				mid = i
				break
			}
		}
		if mid == 0 || mid%2 != 0 {
			return automixBar{}, 0, false
		}
		bar.outSplit, bar.inSplit = old[mid/2*outStride].at-from, new[mid/2*inStride].at-to
		bar.speed = float64(bar.outSplit) / float64(bar.inSplit)
		bar.nextSpeed = float64(outLen-bar.outSplit) / float64(inLen-bar.inSplit)
		if min(bar.speed, bar.nextSpeed) < automixMinSpeed || max(bar.speed, bar.nextSpeed) > automixMaxSpeed || math.Abs(math.Log(bar.speed/bar.nextSpeed)) > .07 {
			return automixBar{}, 0, false
		}
	}
	// Reject a match when the beats inside its measured stretches still disagree.
	limit := min(95*time.Millisecond, max(45*time.Millisecond, inLen/time.Duration(5*pulses)))
	var timing, sumOut, sumIn float64
	var accentsOut, accentsIn [16]float64
	for i := range pulses {
		a, b := old[i*outStride].at, new[i*inStride].at
		offset, stretch := bar.stretch(b - to)
		drift := time.Duration(float64((a - from - offset).Abs()) / stretch)
		if drift > limit {
			return automixBar{}, 0, false
		}
		timing += float64(drift) / float64(limit)
		accentsOut[i], accentsIn[i] = out.accent(a), in.accent(b)
		sumOut += accentsOut[i]
		sumIn += accentsIn[i]
	}
	var accents float64
	if sumOut > 1e-4 && sumIn > 1e-4 {
		accents = 1
		for i := range pulses {
			accents -= .5 * math.Abs(accentsOut[i]/sumOut-accentsIn[i]/sumIn)
		}
	}
	fit := .4*accents - .75*timing/float64(pulses) - .40*math.Abs(math.Log(speed))
	return bar, fit, true
}

// automixPhraseLengthScore rewards longer beat-matched phrases with gentle bonuses for
// standard 4/8/12/16-bar DJ phrasing without overriding strong incoming drops or vocal entries.
func automixPhraseLengthScore(count, stride int) float64 {
	bars := count * stride
	base := 0.08 * float64(min(count, 16))
	switch bars {
	case 4:
		return base + 0.08
	case 8:
		return base + 0.14
	case 12:
		return base + 0.16
	case 16:
		return base + 0.20
	}
	return base
}

func automixStemClash(out, in *beatTimeline, plan *automixPlan, key int) (cost float64, blendable bool) {
	if len(out.stems) == 0 || len(in.stems) == 0 {
		return 0, false
	}
	var vocalInt, instCost, tonalClash, coverage float64
	for at := automixFeatureStep / 2; at < plan.overlap; at += automixFeatureStep {
		src, _ := plan.alignment(at)
		progress := float64(at) / float64(plan.overlap)
		a, b := out.stemAt(src), in.stemAt(plan.cue+at)
		if a.known && b.known {
			if plan.pitchSemitones != 0 {
				a.chroma = rotateChroma(a.chroma, plan.pitchSemitones)
			}
			bass := stemOverlap(a, b, demucsBass)
			other := stemOverlap(a, b, demucsOther)
			vocal := min(a.vocal, b.vocal)
			weight := 4 * progress * (1 - progress)
			harmony := backingClash(a, b, key)
			// Vocal overlap stays integrated over time so competing singers are strictly avoided,
			// while instrumental bass/backing clash is averaged so long 8–16 bar DJ blends aren't
			// unfairly penalized solely for being longer.
			vocalInt += .48 * vocal * weight
			instCost += (.05*bass + .16*other*harmony) * weight
			tonalClash += max(bass, other, vocal) * harmony * weight
			coverage += weight
		}
	}
	// Clear evidence of a mostly percussive or locally compatible overlap can override the track keys.
	blendable = coverage*automixFeatureStep.Seconds() >= .45*plan.overlap.Seconds() && tonalClash < .22*coverage
	meanInst := 0.0
	if coverage > 0 {
		meanInst = instCost / coverage
	}
	return vocalInt*automixFeatureStep.Seconds() + meanInst, blendable
}
