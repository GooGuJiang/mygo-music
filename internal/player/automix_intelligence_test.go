package player

import (
	"math"
	"testing"
	"time"
)

// A track with a fading outro triggers fade-out detection and prevents loops from sampling the decaying tail.
func TestAutomixFadeOutDetectionAndLoopAvoidance(t *testing.T) {
	const oldBar, nextBar = 2640 * time.Millisecond, 1760 * time.Millisecond
	// 10 bars (~26.4 s): first 6 bars steady at full loudness, final 4 bars (~10.5 s) fade out steadily by -18 dB.
	out := automixGrid(oldBar, oldBar, oldBar, oldBar, oldBar, oldBar, oldBar, oldBar, oldBar, oldBar)
	in := automixGrid(nextBar, nextBar, nextBar, nextBar)
	out.energy = make([]automixEnergy, int(out.end/automixFeatureStep))
	out.stems = make([]automixStem, len(out.energy))
	in.stems = make([]automixStem, int(in.end/automixFeatureStep))
	fadeStartAt := 6 * oldBar
	cChroma := [12]float64{0: .5, 4: .25, 7: .25}
	for i := range out.energy {
		at := time.Duration(i) * automixFeatureStep
		gain := 1.0
		if at >= fadeStartAt {
			p := float64(at-fadeStartAt) / float64(out.end-fadeStartAt)
			gain = math.Pow(10, -18.0*p/20.0)
		}
		pwr := 0.05 * gain * gain
		out.energy[i] = automixEnergy{level: pwr, low: 0.4 * pwr, high: 0.2 * pwr}
		out.stems[i] = automixStem{
			known:  true,
			chroma: cChroma,
			power:  [demucsStemCount]float64{0, 0.4 * pwr, 0.3 * pwr, 0.3 * pwr},
		}
	}
	for i := range in.stems {
		in.stems[i] = automixStem{known: true, chroma: cChroma, power: [demucsStemCount]float64{0, .02, .01, .02}}
	}

	fadeDetected, _ := detectFadeOut(out.end, out.energy, 0, nil)
	if fadeDetected == 0 || fadeDetected > fadeStartAt+3*time.Second || fadeDetected < fadeStartAt-2*time.Second {
		t.Fatalf("did not detect fade-out onset near %s: got %s", fadeStartAt, fadeDetected)
	}
	cut := planAutomixLoop(out, in, out.end)
	if cut.end == 0 {
		t.Fatal("expected a clean pre-fade-out loop")
	}
	if cut.end > fadeDetected+200*time.Millisecond {
		t.Fatalf("loop sampled inside the decaying fade-out tail: loop=%s..%s, fadeOutStart=%s", cut.start, cut.end, fadeDetected)
	}
	if decay := segmentDecayDB(out, cut.start, cut.end); decay > 2.2 {
		t.Fatalf("selected loop had excessive internal decay: %.2f dB", decay)
	}
}

// LinkSeg self-similarity and ChordNet cadence closure guide loop selection toward naturally repeating, harmonically closed bars.
func TestAutomixLoopPrefersSelfSimilarClosedGroove(t *testing.T) {
	const oldBar, nextBar = 2640 * time.Millisecond, 1760 * time.Millisecond
	out := automixGrid(oldBar, oldBar, oldBar, oldBar, oldBar, oldBar)
	in := automixGrid(nextBar, nextBar, nextBar, nextBar)
	cChroma := [12]float64{0: .5, 4: .25, 7: .25}
	out.stems = make([]automixStem, int(out.end/automixFeatureStep))
	in.stems = make([]automixStem, int(in.end/automixFeatureStep))
	for i := range out.stems {
		out.stems[i] = automixStem{known: true, chroma: cChroma, power: [demucsStemCount]float64{0, .02, .01, .02}}
	}
	for i := range in.stems {
		in.stems[i] = automixStem{known: true, chroma: cChroma, power: [demucsStemCount]float64{0, .02, .01, .02}}
	}
	// Construct a LinkSeg structure where bar 2 (beats 8..12) repeats bar 1 (high affinity) and bar 3 (beats 12..16) does not.
	n := len(out.events)
	st := &structureAnalysis{
		beatTimes: make([]time.Duration, n),
		bound:     make([]float32, n-1),
		label:     make([][sectionClassCount]float32, n),
		affinity:  make([]uint8, n*n),
		duration:  out.end,
	}
	for i, ev := range out.events {
		st.beatTimes[i] = ev.at
		st.label[i][sectionInst] = 1
	}
	for i := 4; i < 12; i++ {
		for j := 4; j < 12; j++ {
			st.affinity[i*n+j] = 245
		}
	}
	out.structure = st

	// ChordNet timeline: bar 2 resolves V (G=7*14+1) -> I (C=0*14+1), while bar 3 jumps chromatically C# (1*14+1) -> C.
	for at := time.Duration(0); at < out.end; at += chordFrameDuration {
		id := int32(1) // C major
		if at >= 2*oldBar+oldBar/2 && at < 3*oldBar {
			id = 7*14 + 1 // G major (resolves cleanly back to C)
		} else if at >= 3*oldBar+oldBar/2 && at < 4*oldBar {
			id = 1*14 + 1 // C# major (chromatic clash wrapping back to C)
		}
		out.chords = append(out.chords, chordFrame{at: at, chordID: id, confidence: 0.9, chroma: cChroma})
	}
	if sGood, sBad := chordClosureScore(out, 2*oldBar, 3*oldBar, oldBar/4), chordClosureScore(out, 3*oldBar, 4*oldBar, oldBar/4); sGood <= sBad {
		t.Fatalf("V->I closure (%.2f) did not outscore chromatic wrap (%.2f)", sGood, sBad)
	}
	if affGood, affBad := st.loopAffinity(2*oldBar, 3*oldBar), st.loopAffinity(3*oldBar, 4*oldBar); affGood <= affBad {
		t.Fatalf("self-similar bar affinity (%.2f) did not exceed non-repeating bar (%.2f)", affGood, affBad)
	}
}

// ±1 semitone pitch nudging resolves a semitone key clash only on instrumental outros when explicitly enabled.
func TestAutomixPitchNudgeOnlyShiftsInstrumental(t *testing.T) {
	const bar = 2 * time.Second
	out, in := automixGrid(bar, bar, bar, bar, bar, bar), automixGrid(bar, bar, bar, bar, bar, bar)
	cChroma := [12]float64{0: .5, 4: .25, 7: .25}  // C major (key 1)
	csChroma := [12]float64{1: .5, 5: .25, 8: .25} // C# major (key 2)
	for at := time.Duration(0); at < out.end; at += chordFrameDuration {
		out.chords = append(out.chords, chordFrame{at: at, chordID: 1, confidence: 0.9, chroma: cChroma})
		in.chords = append(in.chords, chordFrame{at: at, chordID: 14 + 1, confidence: 0.9, chroma: csChroma})
	}
	out.stems = make([]automixStem, int(out.end/automixFeatureStep))
	in.stems = make([]automixStem, int(in.end/automixFeatureStep))
	for i := range out.stems {
		out.stems[i] = automixStem{known: true, chroma: cChroma, power: [demucsStemCount]float64{0, .02, .01, .03}}
		in.stems[i] = automixStem{known: true, chroma: csChroma, power: [demucsStemCount]float64{0, .02, .01, .03}}
	}
	if disabled := matchBarsWithOptions(out, in, out.end, 0, false); disabled.pitchSemitones != 0 {
		t.Fatalf("applied pitch shift while setting was disabled: %+v", disabled)
	}
	enabled := matchBarsWithOptions(out, in, out.end, 0, true)
	if enabled.pitchSemitones != 1 || enabled.count < 3 {
		t.Fatalf("expected +1 semitone nudge for C->C# instrumental outro: %+v", enabled)
	}
	// Expose singing on the outgoing track: pitch nudge MUST NOT shift exposed vocals.
	for i := range out.stems {
		out.stems[i].vocal = 0.75
	}
	if withVocals := matchBarsWithOptions(out, in, out.end, 0, true); withVocals.pitchSemitones != 0 {
		t.Fatalf("pitch-shifted exposed vocals: %+v", withVocals)
	}
}

// Echo-out cuts drums and bass at the pivot while sustaining a stereo echo tail on the accompaniment.
func TestAutomixEchoOutRendersSmoothTail(t *testing.T) {
	const rate = 48000
	dry := make([]float32, 2*8*rate)
	split := make([][2 * demucsOther]float32, len(dry)/2)
	for i := range split {
		s := float32(0.3 * math.Sin(2*math.Pi*440*float64(i)/rate))
		split[i] = [2 * demucsOther]float32{0.1 * s, 0.1 * s, 0.2, 0.2, 0.2, 0.2}
		dry[2*i] = 0.1*s + 0.2 + 0.2 + s
		dry[2*i+1] = 0.1*s + 0.2 + 0.2 + s
	}
	source := automixStemSource{timeline: &beatTimeline{}, rate: rate, dry: dry, split: split}
	cut := automixEchoCut{pivot: 4 * time.Second, cue: 0, beat: 500 * time.Millisecond, overlap: 2 * time.Second}
	rendered := renderAutomixEchoOut(cut, source)
	if rendered == nil {
		t.Fatal("failed to render echo-out")
	}
	idx := func(at time.Duration) int { return int(int64(at.Seconds()*rate) - rendered.first) }
	// 150 ms after pivot: drums and bass are silenced while echo-out carries non-zero stereo tail.
	post := rendered.frames[idx(4150*time.Millisecond)]
	if post[2*demucsDrums] != 0 || post[2*demucsBass] != 0 {
		t.Fatalf("drums/bass did not drop cleanly at echo-out pivot: %v", post)
	}
	var tailEnergy float64
	for i := idx(4500 * time.Millisecond); i < idx(5500*time.Millisecond); i++ {
		tailEnergy += float64(rendered.frames[i][2*demucsOther]*rendered.frames[i][2*demucsOther] +
			rendered.frames[i][2*demucsOther+1]*rendered.frames[i][2*demucsOther+1])
	}
	if tailEnergy <= 1.0 {
		t.Fatalf("echo-out tail had almost no wet energy: %f", tailEnergy)
	}
}

// Tracks without steady downbeats receive a harmonic S-curve crossfade instead of aborting.
func TestAutomixBeatlessHarmonicBlend(t *testing.T) {
	out := &beatTimeline{start: 0, end: 20 * time.Second}
	in := &beatTimeline{start: 0, end: 20 * time.Second}
	out.structure = &structureAnalysis{fadeOutStart: 16 * time.Second, silenceStart: 19 * time.Second}
	in.structure = &structureAnalysis{introEnd: 2 * time.Second}
	cChroma := [12]float64{0: .5, 4: .25, 7: .25}
	for at := time.Duration(0); at < 20*time.Second; at += chordFrameDuration {
		out.chords = append(out.chords, chordFrame{at: at, chordID: 1, confidence: 0.9, chroma: cChroma})
		in.chords = append(in.chords, chordFrame{at: at, chordID: 1, confidence: 0.9, chroma: cChroma})
	}
	plan := planAutomixBeatless(out, in, 20*time.Second, 0)
	if !plan.timed() || plan.mode != AutomixModeHarmonic || plan.overlap < 4*time.Second || plan.cue < 2*time.Second {
		t.Fatalf("unexpected beatless harmonic blend plan: %+v", plan)
	}
}

// LinkSeg-9c section labels merge adjacent identical segments and include Pre-chorus and Post-chorus, while ChordNet spans suppress sub-260ms flicker.
func TestTrackSectionsAndChordsTimeline(t *testing.T) {
	sections := buildTrackSections([]structureSegment{
		{start: 0, end: 10 * time.Second, label: SectionIntro},
		{start: 10 * time.Second, end: 25 * time.Second, label: SectionVerse},
		{start: 25 * time.Second, end: 35 * time.Second, label: SectionPreChorus},
		{start: 35 * time.Second, end: 50 * time.Second, label: SectionChorus},
		{start: 50 * time.Second, end: 60 * time.Second, label: SectionChorus},
		{start: 60 * time.Second, end: 70 * time.Second, label: SectionPostChorus},
		{start: 70 * time.Second, end: 80 * time.Second, label: SectionOutro},
	})
	if len(sections) != 6 || sections[2].Label != "Pre" || sections[3].End != 60*time.Second || sections[4].Label != "Post" {
		t.Fatalf("unexpected LinkSeg-9c merged sections: %+v", sections)
	}
	var frames []chordFrame
	for i := range 20 {
		id := int32(1) // C
		if i == 8 {
			id = 7*14 + 1 // single 93ms G blip should be absorbed
		} else if i >= 12 {
			id = 9*14 + 0 // Am
		}
		frames = append(frames, chordFrame{at: time.Duration(i) * chordFrameDuration, chordID: id, confidence: 0.9})
	}
	chords := mergeChordFrames(frames, 2*time.Second)
	if len(chords) != 2 || chords[0].Name != "C" || chords[1].Name != "Am" {
		t.Fatalf("expected clean merged C -> Am chord timeline, got %+v", chords)
	}
	p := New(func(func()) {})
	s := &demucsStream{}
	s.trackMap.Store(&trackAnalysisMap{sections: sections, chords: chords})
	p.stream = s
	if sec, ok := p.TrackSectionAt(30 * time.Second); !ok || sec.Label != "Pre" {
		t.Fatalf("expected Pre at 30s, got %+v (%v)", sec, ok)
	}
	if ch, ok := p.TrackChordAt(1500 * time.Millisecond); !ok || ch.Name != "Am" {
		t.Fatalf("expected Am at 1.5s, got %+v (%v)", ch, ok)
	}
}

// Streaming chord and section merge helpers keep out-of-order seek-ahead windows,
// coalesce seamless chunk boundaries, and fill beat grids across unscanned regions.
func TestStreamingTrackMapMergeAndLongTrackWindows(t *testing.T) {
	// Range tracker handles out-of-order seek jumps and finds the next uncovered gap.
	var covered []timeRange
	covered = addTimeRange(covered, 0, 24*time.Second)
	covered = addTimeRange(covered, 60*time.Second, 84*time.Second)
	if !rangeCovers(covered, 12*time.Second) || rangeCovers(covered, 40*time.Second) || !rangeCovers(covered, 70*time.Second) {
		t.Fatalf("unexpected coverage state: %+v", covered)
	}
	gs, ge, ok := nextUncoveredRange(covered, 10*time.Second, 90*time.Second)
	if !ok || gs != 24*time.Second || ge != 60*time.Second {
		t.Fatalf("nextUncoveredRange = [%v, %v) (%v), want [24s, 60s)", gs, ge, ok)
	}

	// Out-of-order chord chunks merge cleanly and coalesce matching chords across boundaries.
	chords := mergeTrackChords(nil, []TrackChord{
		{Start: 0, End: 12 * time.Second, Name: "C"},
		{Start: 12 * time.Second, End: 24 * time.Second, Name: "G"},
	}, 0, 24*time.Second)
	chords = mergeTrackChords(chords, []TrackChord{
		{Start: 23 * time.Second, End: 36 * time.Second, Name: "G"},
		{Start: 36 * time.Second, End: 48 * time.Second, Name: "Am"},
	}, 23*time.Second, 48*time.Second)
	if len(chords) != 3 || chords[1].Name != "G" || chords[1].Start != 12*time.Second || chords[1].End != 36*time.Second {
		t.Fatalf("expected seamless merged C / G(12-36s) / Am, got %+v", chords)
	}

	// Sliding section windows preserve earlier regions while replacing the refined range.
	secs := mergeTrackSections(nil, []TrackSection{
		{Start: 0, End: 20 * time.Second, Kind: SectionIntro, Label: "Intro"},
		{Start: 20 * time.Second, End: 40 * time.Second, Kind: SectionVerse, Label: "Verse"},
	}, 0, 40*time.Second)
	secs = mergeTrackSections(secs, []TrackSection{
		{Start: 35 * time.Second, End: 60 * time.Second, Kind: SectionVerse, Label: "Verse"},
		{Start: 60 * time.Second, End: 90 * time.Second, Kind: SectionChorus, Label: "Chorus"},
	}, 35*time.Second, 90*time.Second)
	if len(secs) != 3 || secs[1].Kind != SectionVerse || secs[1].End != 60*time.Second || secs[2].Kind != SectionChorus {
		t.Fatalf("unexpected merged streaming sections: %+v", secs)
	}

	// streamingBeatGrid uses detected median tempo (~0.4s = 150 BPM) to extrapolate unscanned windows.
	beats := []beatEvent{
		{at: 0}, {at: 400 * time.Millisecond}, {at: 800 * time.Millisecond}, {at: 1200 * time.Millisecond},
	}
	grid := streamingBeatGrid(beats, 10*time.Second, 8*time.Second)
	if len(grid) < 18 || len(grid) > 22 {
		t.Fatalf("expected ~20 beats in 8s at 150 BPM, got %d (%v)", len(grid), grid)
	}
	for i := 1; i < len(grid); i++ {
		if grid[i] <= grid[i-1] {
			t.Fatalf("non-monotonic beat grid at %d: %v", i, grid)
		}
	}
}

// Regression test: loop wrap must continue forward across seam without jumping backward
// by automixLoopSeam, Echo-Out must not hard-gate a loud burst before pivot, and handoffGains
// must enter gently with zero slope at progress=0.
func TestAutomixLoopWrapAndEchoOutContinuity(t *testing.T) {
	const rate = 48000
	dry := make([]float32, 2*8*rate)
	split := make([][2 * demucsOther]float32, len(dry)/2)
	for i := range split {
		// Smooth 220 Hz tone on accompaniment, gentle drum/bass levels.
		v := float32(0.35 * math.Sin(2*math.Pi*220*float64(i)/rate))
		split[i] = [2 * demucsOther]float32{0.15 * v, 0.15 * v, 0.1 * v, 0.1 * v, 0.1 * v, 0.1 * v}
		dry[2*i] = v
		dry[2*i+1] = v
	}
	source := automixStemSource{timeline: &beatTimeline{}, rate: rate, dry: dry, split: split}

	// 1. Loop wrap continuity right across seam (3.0s).
	cut := automixLoopCut{start: time.Second, end: 3 * time.Second, voice: 400 * time.Millisecond, beat: 500 * time.Millisecond, overlap: 2 * time.Second, bars: 1}
	loop := renderAutomixLoop(cut, &beatTimeline{}, rate, 0, dry, split)
	if loop == nil {
		t.Fatal("failed to render loop")
	}
	sumL := func(f [2 * demucsStemCount]float32) float32 {
		return f[0] + f[2] + f[4] + f[6]
	}
	seamIdx := int(int64(3*rate) - loop.first)
	if delta := math.Abs(float64(sumL(loop.frames[seamIdx]) - sumL(loop.frames[seamIdx-1]))); delta > 0.03 {
		t.Fatalf("loop seam click/jump at wrap: delta=%.4f (prev=%.4f, cur=%.4f)", delta, sumL(loop.frames[seamIdx-1]), sumL(loop.frames[seamIdx]))
	}

	// 2. Echo-Out continuity: no step-function burst or amplitude spike anywhere across render.
	ec := automixEchoCut{pivot: 4 * time.Second, cue: 0, beat: 500 * time.Millisecond, overlap: 2 * time.Second}
	echo := renderAutomixEchoOut(ec, source)
	if echo == nil {
		t.Fatal("failed to render echo-out")
	}
	var maxStep, peak float64
	for i := 1; i < len(echo.frames); i++ {
		cur := float64(sumL(echo.frames[i]))
		prev := float64(sumL(echo.frames[i-1]))
		maxStep = max(maxStep, math.Abs(cur-prev))
		peak = max(peak, math.Abs(cur))
	}
	if maxStep > 0.03 {
		t.Fatalf("Echo-Out had a sudden step/click: max sample delta=%.4f", maxStep)
	}
	if peak > 0.50 {
		t.Fatalf("Echo-Out spiked louder than dry signal (0.35): peak=%.4f", peak)
	}

	// 3. Smooth handoffGains entry (no sqrt cliff at progress=0.05).
	if _, in := handoffGains(0.05, 0.8, 0.8); in > 0.04 {
		t.Fatalf("handoffGains entered too abruptly at 5%% progress: in=%.4f", in)
	}
}

// Long harmonically compatible beat-matched phrases (8–16 bars) stay intact when stems are
// analyzed instead of collapsing to short cuts, and plan a deep Bass Swap near the midpoint downbeat.
func TestAutomixLongPhraseBeatmatchAndBassSwap(t *testing.T) {
	const bar = 2 * time.Second
	lengths := make([]time.Duration, 16)
	for i := range lengths {
		lengths[i] = bar
	}
	out, in := automixGrid(lengths...), automixGrid(lengths...)
	cMaj := [12]float64{0: .5, 4: .25, 7: .25}
	for _, grid := range []*beatTimeline{out, in} {
		grid.stems = make([]automixStem, int(grid.end/automixFeatureStep))
		for i := range grid.stems {
			grid.stems[i] = automixStem{
				known:  true,
				chroma: cMaj,
				power:  [demucsStemCount]float64{0, .04, .05, .03},
			}
		}
	}
	plan := matchBars(out, in, out.end, 0)
	if plan.inBars < 12 || plan.beats < 48 {
		t.Fatalf("expected long 12–16 bar phrase beatmatch with stems, got %d bars (%d beats): %+v", plan.inBars, plan.beats, plan)
	}
	if !plan.stems.analyzed || plan.stems.in[demucsBass].depth < 0.80 {
		t.Fatalf("expected deep Neural Mix Bass Swap (>=0.80) on dual-bass long phrase, got %+v", plan.stems.in[demucsBass])
	}
	// Full-length tracks unlock the 36s stitched pair analysis window.
	outStart, outEnd, inStart, inEnd := selectAutomixWindows(nil, nil, 3*time.Minute, 3*time.Minute)
	if outEnd-outStart != automixPairWindow || inEnd-inStart != automixPairWindow {
		t.Fatalf("expected %v pair windows for 3m tracks, got out=%v in=%v", automixPairWindow, outEnd-outStart, inEnd-inStart)
	}
}

// Regression test: an audible musical intro conservatively tagged as Silence by LinkSeg
// promotes to its runner-up musical class (Intro), whereas true dead silence stays Silence.
func TestBuildTrackSectionsPromotesAudibleSilence(t *testing.T) {
	st := &structureAnalysis{
		beatTimes: []time.Duration{0, 5 * time.Second, 10 * time.Second, 20 * time.Second, 25 * time.Second},
		label: [][sectionClassCount]float32{
			{sectionSilence: 0.55, sectionIntro: 0.40},
			{sectionSilence: 0.55, sectionIntro: 0.40},
			{sectionVerse: 0.90},
			{sectionSilence: 0.95, sectionOutro: 0.04},
			{sectionSilence: 0.95, sectionOutro: 0.04},
		},
		segments: []structureSegment{
			{start: 0, end: 10 * time.Second, label: sectionSilence},
			{start: 10 * time.Second, end: 20 * time.Second, label: sectionVerse},
			{start: 20 * time.Second, end: 30 * time.Second, label: sectionSilence},
		},
	}
	energy := make([]automixEnergy, int(30*time.Second/automixFeatureStep))
	for i := range energy {
		at := time.Duration(i) * automixFeatureStep
		if at < 20*time.Second {
			energy[i].level = 0.01 // audible music (-20 dBFS)
		} else {
			energy[i].level = 1e-7 // true dead silence (-70 dBFS)
		}
	}
	secs := buildTrackSectionsWithAudio(st, energy)
	if len(secs) != 3 || secs[0].Kind != SectionIntro || secs[0].Label != "Intro" || secs[2].Kind != SectionSilence {
		t.Fatalf("unexpected promoted sections: %+v", secs)
	}
}
