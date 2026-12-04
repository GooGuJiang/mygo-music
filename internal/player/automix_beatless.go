package player

import (
	"math"
	"time"
)

// planAutomixBeatless builds a harmonic, loudness-aware S-curve crossfade for tracks without
// a steady rhythmic grid (ballads, classical, acoustic, rubato, ambient), using LinkSeg structure
// and ChordNet/chroma harmony instead of aborting.
func planAutomixBeatless(out, in *beatTimeline, end, position time.Duration) automixPlan {
	if out == nil || in == nil || end < 8*time.Second {
		return automixPlan{}
	}
	effectiveEnd := end
	if out.structure != nil {
		if out.structure.fadeOutStart > 6*time.Second {
			effectiveEnd = min(end, out.structure.fadeOutStart+1500*time.Millisecond)
		} else if out.structure.silenceStart > 6*time.Second {
			effectiveEnd = min(end, out.structure.silenceStart)
		}
	}
	if effectiveEnd <= position+automixLead+automixAhead+2*time.Second {
		return automixPlan{}
	}
	inCueBase := time.Duration(0)
	if in.structure != nil && in.structure.introEnd > 500*time.Millisecond && in.structure.introEnd < 20*time.Second {
		inCueBase = in.structure.introEnd
	}
	best := automixPlan{}
	bestScore := math.Inf(-1)

	for _, overlap := range [...]time.Duration{4 * time.Second, 6 * time.Second} {
		if overlap > effectiveEnd-position-automixLead-time.Second {
			continue
		}
		// Search candidate exit anchors ending near effectiveEnd and entry cues near inCueBase.
		for back := time.Duration(0); back <= 4*time.Second; back += time.Second {
			outEnd := effectiveEnd - back
			target := outEnd - overlap
			if target <= position+automixLead+automixAhead+250*time.Millisecond {
				continue
			}
			outKey := out.keyBetween(target, outEnd)
			for cueOff := time.Duration(0); cueOff <= 4*time.Second; cueOff += time.Second {
				cue := inCueBase + cueOff
				if cue+overlap > in.end {
					continue
				}
				inKey := in.keyBetween(cue, cue+overlap)
				key := harmonicMatch(outKey, inKey)
				// Evaluate local loudness smoothness and structural boundaries.
				outDB, okOut := segmentLoudnessDB(out, target, outEnd)
				inDB, okIn := segmentLoudnessDB(in, cue, cue+overlap)
				loudJump := 0.0
				if okOut && okIn {
					loudJump = math.Abs(outDB-inDB) / 12.0
				}
				structBonus := 0.0
				if out.structure != nil {
					structBonus += 0.5 * out.structure.boundaryScore(target)
				}
				if in.structure != nil {
					structBonus += 0.5 * in.structure.boundaryScore(cue)
				}
				score := 0.55*float64(key) + structBonus - 0.30*loudJump - 0.08*(back+cueOff).Seconds()
				if overlap == 6*time.Second && key >= 1 {
					score += 0.25
				}
				if score > bestScore {
					bestScore = score
					best = automixPlan{
						mode:    AutomixModeHarmonic,
						bridge:  true,
						target:  target,
						cue:     cue,
						overlap: overlap,
						pivot:   overlap / 2,
					}
				}
			}
		}
	}
	if best.mode == AutomixModeHarmonic {
		// Gentle stem ramps when Demucs stems are active so vocals never collide awkwardly.
		best.stems.out[demucsVocals] = automixStemRamp{0, best.overlap * 2 / 5, .70}
		best.stems.in[demucsVocals] = automixStemRamp{best.overlap * 3 / 5, best.overlap, .70}
		best.stems.out[demucsBass] = automixStemRamp{best.overlap / 4, best.overlap * 3 / 4, .45}
		best.stems.in[demucsBass] = automixStemRamp{best.overlap / 4, best.overlap * 3 / 4, .45}
		best.stems.out[demucsDrums] = automixStemRamp{best.overlap / 4, best.overlap * 3 / 4, .40}
		best.stems.in[demucsDrums] = automixStemRamp{best.overlap / 4, best.overlap * 3 / 4, .40}
		best.stems.out[demucsOther] = automixStemRamp{best.overlap / 5, best.overlap * 4 / 5, .20}
		best.stems.in[demucsOther] = automixStemRamp{best.overlap / 5, best.overlap * 4 / 5, .20}
	}
	return best
}
