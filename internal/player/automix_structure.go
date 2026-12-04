package player

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"sort"
	"time"
	"unsafe"
)

const (
	SectionSilence    = iota // 0
	SectionVerse             // 1
	SectionChorus            // 2
	SectionIntro             // 3
	SectionOutro             // 4
	SectionInst              // 5
	SectionBridge            // 6
	SectionPreChorus         // 7
	SectionPostChorus        // 8
	sectionClassCount        // 9
)

const (
	sectionSilence    = SectionSilence
	sectionVerse      = SectionVerse
	sectionChorus     = SectionChorus
	sectionIntro      = SectionIntro
	sectionOutro      = SectionOutro
	sectionInst       = SectionInst
	sectionBridge     = SectionBridge
	sectionPreChorus  = SectionPreChorus
	sectionPostChorus = SectionPostChorus
)

// TrackSection is one functional structural section of the playing track from LinkSeg-9c.
type TrackSection struct {
	Start, End time.Duration
	Kind       int
	Label      string
}

// TrackChord is one merged chord span of the playing track from ChordNet 2E1D.
type TrackChord struct {
	Start, End time.Duration
	Name       string
}

// SectionLabel returns the compact display label for a LinkSeg-9c section class.
func SectionLabel(kind int) string {
	switch kind {
	case SectionIntro:
		return "Intro"
	case SectionVerse:
		return "Verse"
	case SectionPreChorus:
		return "Pre"
	case SectionChorus:
		return "Chorus"
	case SectionPostChorus:
		return "Post"
	case SectionBridge:
		return "Bridge"
	case SectionInst:
		return "Inst"
	case SectionOutro:
		return "Outro"
	default:
		return ""
	}
}

func buildTrackSections(segments []structureSegment) []TrackSection {
	if len(segments) == 0 {
		return nil
	}
	out := make([]TrackSection, 0, len(segments))
	for _, seg := range segments {
		if seg.end <= seg.start {
			continue
		}
		if len(out) > 0 && out[len(out)-1].Kind == seg.label {
			out[len(out)-1].End = seg.end
			continue
		}
		out = append(out, TrackSection{
			Start: seg.start,
			End:   seg.end,
			Kind:  seg.label,
			Label: SectionLabel(seg.label),
		})
	}
	return out
}

// buildTrackSectionsWithAudio builds display sections from LinkSeg-9c and promotes any
// audible musical segment (>= -42 dBFS, e.g. quiet ambient synth intros) that LinkSeg
// conservatively tagged as Silence to its strongest non-silence musical class.
func buildTrackSectionsWithAudio(st *structureAnalysis, energy []automixEnergy) []TrackSection {
	if st == nil || len(st.segments) == 0 {
		return nil
	}
	const audibleFloor = 6.3e-5 // ~ -42 dBFS mean power
	segs := make([]structureSegment, len(st.segments))
	copy(segs, st.segments)
	if len(energy) > 0 && len(st.label) == len(st.beatTimes) {
		for i := range segs {
			if segs[i].label != sectionSilence {
				continue
			}
			lo := max(0, int(segs[i].start/automixFeatureStep))
			hi := min(len(energy), int(segs[i].end/automixFeatureStep))
			if hi <= lo {
				continue
			}
			var sum float64
			for _, e := range energy[lo:hi] {
				sum += e.level
			}
			if sum/float64(hi-lo) < audibleFloor {
				continue
			}
			// Audible music: vote among non-silence classes (1..sectionClassCount-1).
			var sums [sectionClassCount]float64
			for b, t := range st.beatTimes {
				if t >= segs[i].start && t < segs[i].end {
					for c := 1; c < sectionClassCount; c++ {
						sums[c] += float64(st.label[b][c])
					}
				}
			}
			bestC, bestV := sectionInst, -1.0
			for c := 1; c < sectionClassCount; c++ {
				if sums[c] > bestV {
					bestC, bestV = c, sums[c]
				}
			}
			if bestV <= 0 {
				if i == 0 {
					bestC = sectionIntro
				} else if i == len(segs)-1 {
					bestC = sectionOutro
				}
			}
			segs[i].label = bestC
		}
	}
	return buildTrackSections(segs)
}

var errStructureUnavailable = errors.New("LinkSeg structure model is unavailable")

type structureSegment struct {
	start, end time.Duration
	label      int
}

type structureAnalysis struct {
	beatTimes    []time.Duration
	bound        []float32
	label        [][sectionClassCount]float32
	affinity     []uint8 // row-major [N*N]: 0..255 = round(255 * P(same_segment || same_section))
	segments     []structureSegment
	fadeOutStart time.Duration // 0 if no monotonic fade-out detected before silenceStart
	silenceStart time.Duration // onset of trailing silence (or track end)
	introEnd     time.Duration // first non-silence musical entry (or end of dead intro)
	duration     time.Duration
}

func (w *demucsWorker) analyzeStructure(rate int, mono []float32, beats []float32) (*structureAnalysis, error) {
	if !w.structure {
		return nil, errStructureUnavailable
	}
	if len(mono) == 0 {
		return &structureAnalysis{}, nil
	}
	if w.abort != nil {
		defer time.AfterFunc(25*time.Second, w.abort).Stop()
	}
	var header [12]byte
	binary.LittleEndian.PutUint32(header[0:4], (2<<29)|uint32(len(mono)))
	binary.LittleEndian.PutUint32(header[4:8], uint32(rate))
	binary.LittleEndian.PutUint32(header[8:12], uint32(len(beats)))
	if _, err := w.input.Write(header[:]); err != nil {
		return nil, err
	}
	if len(beats) > 0 {
		bBytes := unsafe.Slice((*byte)(unsafe.Pointer(&beats[0])), 4*len(beats))
		if _, err := w.input.Write(bBytes); err != nil {
			return nil, err
		}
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
		w.structure = false
		return nil, errStructureUnavailable
	}
	if count == 0 {
		return &structureAnalysis{}, nil
	}
	if count < 4 || count > 1500 {
		return nil, errors.New("invalid LinkSeg beat count")
	}
	n := int(count)
	beatSec := make([]float32, n)
	if _, err := io.ReadFull(w.output, unsafe.Slice((*byte)(unsafe.Pointer(&beatSec[0])), 4*n)); err != nil {
		return nil, err
	}
	bound := make([]float32, n-1)
	if _, err := io.ReadFull(w.output, unsafe.Slice((*byte)(unsafe.Pointer(&bound[0])), 4*(n-1))); err != nil {
		return nil, err
	}
	rawLabel := make([]float32, n*sectionClassCount)
	if _, err := io.ReadFull(w.output, unsafe.Slice((*byte)(unsafe.Pointer(&rawLabel[0])), 4*len(rawLabel))); err != nil {
		return nil, err
	}
	affinity := make([]uint8, n*n)
	if _, err := io.ReadFull(w.output, affinity); err != nil {
		return nil, err
	}
	res := &structureAnalysis{
		beatTimes: make([]time.Duration, n),
		bound:     bound,
		label:     make([][sectionClassCount]float32, n),
		affinity:  affinity,
		duration:  time.Duration(float64(len(mono)) / float64(rate) * float64(time.Second)),
	}
	for i, s := range beatSec {
		res.beatTimes[i] = time.Duration(float64(s) * float64(time.Second))
		copy(res.label[i][:], rawLabel[i*sectionClassCount:(i+1)*sectionClassCount])
	}
	res.segments = decodeStructureSegments(res, res.duration)
	return res, nil
}

// decodeStructureSegments ports LinkSeg's post_processing.py peak picking and mode section labeling.
func decodeStructureSegments(a *structureAnalysis, duration time.Duration) []structureSegment {
	n := len(a.beatTimes)
	if n < 4 || len(a.bound) != n-1 || len(a.label) != n {
		return nil
	}
	mid := make([]float64, n-1)
	for i := range n - 1 {
		mid[i] = 0.5 * (a.beatTimes[i].Seconds() + a.beatTimes[i+1].Seconds())
	}
	const maxPast, maxFuture = 8.0, 8.0
	var peaks []int
	for i := 1; i < len(a.bound)-1; i++ {
		limitLeft, limitRight := 0, len(mid)-1
		for k := i; k > 0; k-- {
			if mid[i]-mid[k] > maxFuture {
				limitLeft = k - 1
				break
			}
		}
		for k := i; k < len(mid); k++ {
			if mid[k]-mid[i] > maxPast {
				limitRight = k - 1
				break
			}
		}
		maxLeft := math.Inf(-1)
		for j := i - 1; j > limitLeft; j-- {
			maxLeft = max(maxLeft, float64(a.bound[j]))
		}
		if math.IsInf(maxLeft, -1) {
			maxLeft = 0
		}
		maxRight := math.Inf(-1)
		for j := i + 1; j < limitRight; j++ {
			maxRight = max(maxRight, float64(a.bound[j]))
		}
		if math.IsInf(maxRight, -1) {
			maxRight = 10
		}
		v := float64(a.bound[i])
		if maxLeft < v && v > maxRight && v > 0 {
			peaks = append(peaks, i)
		}
	}
	idxs := make([]int, 0, len(peaks)+2)
	idxs = append(idxs, 0)
	idxs = append(idxs, peaks...)
	idxs = append(idxs, len(mid)-1)
	times := make([]time.Duration, 0, len(peaks)+2)
	times = append(times, 0)
	for _, p := range peaks {
		times = append(times, time.Duration(mid[p]*float64(time.Second)))
	}
	times = append(times, duration)

	segments := make([]structureSegment, 0, len(idxs)-1)
	for i := 0; i+1 < len(idxs); i++ {
		left, right := idxs[i], idxs[i+1]
		var counts [sectionClassCount]int
		for r := left; r < right && r < len(a.label); r++ {
			bestC := 0
			for c := 1; c < sectionClassCount; c++ {
				if a.label[r][c] > a.label[r][bestC] {
					bestC = c
				}
			}
			counts[bestC]++
		}
		bestLabel, bestCount := 0, -1
		for c := range sectionClassCount {
			if counts[c] > bestCount {
				bestLabel, bestCount = c, counts[c]
			}
		}
		segments = append(segments, structureSegment{start: times[i], end: times[i+1], label: bestLabel})
	}
	return segments
}

func (a *structureAnalysis) beatIndex(at time.Duration) int {
	if a == nil || len(a.beatTimes) == 0 {
		return -1
	}
	i := sort.Search(len(a.beatTimes), func(k int) bool { return a.beatTimes[k] >= at })
	if i == len(a.beatTimes) {
		return len(a.beatTimes) - 1
	}
	if i > 0 && at-a.beatTimes[i-1] < a.beatTimes[i]-at {
		return i - 1
	}
	return i
}

// sectionAt returns the dominant functional section label and its probability at timestamp at.
func (a *structureAnalysis) sectionAt(at time.Duration) (int, float64) {
	if a == nil || len(a.label) == 0 {
		return sectionInst, 0
	}
	i := a.beatIndex(at)
	if i < 0 {
		return sectionInst, 0
	}
	bestC := 0
	for c := 1; c < sectionClassCount; c++ {
		if a.label[i][c] > a.label[i][bestC] {
			bestC = c
		}
	}
	return bestC, float64(a.label[i][bestC])
}

// boundaryScore returns the strongest LinkSeg structural boundary activation near at.
func (a *structureAnalysis) boundaryScore(at time.Duration) float64 {
	if a == nil || len(a.bound) == 0 {
		return 0
	}
	best := 0.0
	for i := range a.bound {
		mid := (a.beatTimes[i] + a.beatTimes[i+1]) / 2
		if (mid - at).Abs() <= 400*time.Millisecond {
			best = max(best, float64(a.bound[i]))
		}
	}
	return best
}

// loopAffinity measures how well [start, end) behaves as a repeating, homogeneous musical loop
// using LinkSeg's pairwise self-similarity matrix apred.
func (a *structureAnalysis) loopAffinity(start, end time.Duration) float64 {
	if a == nil || len(a.beatTimes) < 4 || len(a.affinity) != len(a.beatTimes)*len(a.beatTimes) || end <= start {
		return 0
	}
	n := len(a.beatTimes)
	i0, i1 := a.beatIndex(start), a.beatIndex(end)
	if i0 < 0 || i1 <= i0 || i1 >= n {
		return 0
	}
	span := i1 - i0
	// 1. Internal homogeneity: avoid spanning across a hard structural boundary.
	var internal float64
	var internalN int
	for i := i0; i < i1; i++ {
		for j := i + 1; j < i1; j++ {
			internal += float64(a.affinity[i*n+j]) / 255.0
			internalN++
		}
	}
	homogeneity := 1.0
	if internalN > 0 {
		homogeneity = internal / float64(internalN)
	}
	// 2. Diagonal repetition: compare [i0..i1) against the preceding or following span of identical length.
	bestRepeat := 0.0
	for _, shift := range [...]int{-span, span} {
		var sum float64
		var cnt int
		for k := range span {
			p, q := i0+k, i0+k+shift
			if q >= 0 && q < n {
				sum += float64(a.affinity[p*n+q]) / 255.0
				cnt++
			}
		}
		if cnt >= max(2, span/2) {
			bestRepeat = max(bestRepeat, sum/float64(cnt))
		}
	}
	// 3. Seam continuity: affinity between the last beat of the loop and its first beat.
	seam := float64(a.affinity[(i1-1)*n+i0]) / 255.0
	return 0.45*bestRepeat + 0.30*homogeneity + 0.25*seam
}

// detectFadeOut locates trailing silence and monotonic fade-out onset so loops and transitions
// exit cleanly before a decaying outro instead of repeating a fade-out.
func detectFadeOut(duration time.Duration, energy []automixEnergy, energyStart time.Duration, s *structureAnalysis) (fadeOutStart, silenceStart time.Duration) {
	silenceStart = duration
	if len(energy) < 20 || duration <= 0 {
		return 0, silenceStart
	}
	// 1. Locate trailing silence onset (< -46 dBFS or LinkSeg silence).
	const silenceFloor = 2.5e-5 // ~ -46 dBFS RMS^2
	lastSound := len(energy) - 1
	for lastSound >= 0 && energy[lastSound].level < silenceFloor {
		lastSound--
	}
	if lastSound < len(energy)-1 {
		silenceStart = min(duration, energyStart+time.Duration(lastSound+1)*automixFeatureStep)
	}
	if s != nil {
		for i := len(s.beatTimes) - 1; i >= 0; i-- {
			if s.label[i][sectionSilence] >= 0.68 {
				if s.beatTimes[i] < silenceStart && duration-s.beatTimes[i] <= 20*time.Second {
					silenceStart = s.beatTimes[i]
				}
			} else {
				break
			}
		}
	}

	// 2. Compute 1.5-second window dB loudness trace across the final 45 s before silenceStart.
	const winStep = 1500 * time.Millisecond
	const binsPerWin = int(winStep / automixFeatureStep)
	scanStart := max(energyStart, silenceStart-45*time.Second)
	startIdx := max(0, int((scanStart-energyStart)/automixFeatureStep))
	endIdx := min(len(energy), int((silenceStart-energyStart)/automixFeatureStep))
	if endIdx-startIdx < 3*binsPerWin {
		return 0, silenceStart
	}

	type dbWin struct {
		at time.Duration
		db float64
	}
	var wins []dbWin
	for i := startIdx; i+binsPerWin <= endIdx; i += binsPerWin {
		var sum float64
		for _, e := range energy[i : i+binsPerWin] {
			sum += e.level
		}
		rms2 := sum / float64(binsPerWin)
		db := 10 * math.Log10(max(rms2, 1e-10))
		wins = append(wins, dbWin{at: energyStart + time.Duration(i)*automixFeatureStep, db: db})
	}
	if len(wins) < 3 {
		return 0, silenceStart
	}

	// Compute reference loudness from the upper quartile of the scanned tail.
	dbs := make([]float64, len(wins))
	for i, w := range wins {
		dbs[i] = w.db
	}
	sort.Float64s(dbs)
	refDB := dbs[len(dbs)*3/4]

	// Walk backward from the last window to find the monotonic decay ramp onset.
	last := len(wins) - 1
	if refDB-wins[last].db < 3.5 {
		return 0, silenceStart
	}
	rampStart := last
	for i := last - 1; i >= 0; i-- {
		drop := wins[i].db - wins[i+1].db
		overall := wins[i].db - wins[last].db
		if drop >= 0.8 || (drop >= -0.35 && overall >= 4.0 && i > 0 && wins[i-1].db-wins[i].db >= 1.0) {
			rampStart = i
		} else {
			break
		}
	}
	totalDrop := wins[rampStart].db - wins[last].db
	inOutro := false
	if s != nil {
		cls, prob := s.sectionAt(wins[rampStart].at + winStep)
		inOutro = (cls == sectionOutro || cls == sectionSilence) && prob >= 0.35
	}
	minDrop := 4.5
	if inOutro {
		minDrop = 3.5
	}
	if last-rampStart >= 2 && totalDrop >= minDrop {
		// Step slightly forward to the first window that actually begins dropping below refDB - 1.0 dB.
		onset := wins[rampStart].at
		for k := rampStart; k <= last; k++ {
			if wins[k].db <= refDB-1.2 {
				onset = wins[k].at
				break
			}
		}
		if onset > 6*time.Second && onset < silenceStart {
			fadeOutStart = onset
		}
	}
	return fadeOutStart, silenceStart
}

// detectIntroEntry locates where real musical content starts after leading silence or ambient lead-in.
func detectIntroEntry(duration time.Duration, energy []automixEnergy, energyStart time.Duration, s *structureAnalysis) time.Duration {
	const soundFloor = 4e-5 // ~ -44 dBFS
	var firstSound time.Duration
	for i, e := range energy {
		if e.level >= soundFloor {
			firstSound = energyStart + time.Duration(i)*automixFeatureStep
			break
		}
	}
	if s == nil || len(s.segments) == 0 {
		return min(firstSound, max(0, duration-8*time.Second))
	}
	for _, seg := range s.segments {
		if seg.label != sectionSilence {
			if seg.start > firstSound && seg.start <= 25*time.Second {
				firstSound = seg.start
			}
			break
		}
	}
	return min(firstSound, max(0, duration-8*time.Second))
}

// selectAutomixWindows chooses the outgoing and incoming analysis windows (up to 36s on full tracks,
// 24s on shorter clips) using full-track structure and fade-out detection, giving 8–16 bar phrases
// room to breathe while avoiding dead fade-out tails and silent intros.
func selectAutomixWindows(outStruct, inStruct *structureAnalysis, outDuration, inDuration time.Duration) (outStart, outWindowEnd, inStart, inWindowEnd time.Duration) {
	win := automixWindow
	if outDuration > automixWindow+6*time.Second {
		win = automixPairWindow
	}
	outWindowEnd = outDuration
	if outStruct != nil {
		if outStruct.fadeOutStart > 6*time.Second {
			// Anchor the analysis window so ~32s lies BEFORE the fade-out onset and ~4s covers the ramp.
			outWindowEnd = min(outDuration, outStruct.fadeOutStart+4*time.Second)
		} else if outStruct.silenceStart > 6*time.Second && outStruct.silenceStart < outDuration {
			outWindowEnd = min(outDuration, outStruct.silenceStart+time.Second)
		}
	}
	outStart = max(0, outWindowEnd-win)

	inWin := automixWindow
	if inDuration > automixWindow+6*time.Second {
		inWin = automixPairWindow
	}
	inStart = 0
	if inStruct != nil && inStruct.introEnd > 1500*time.Millisecond && inStruct.introEnd < inDuration-8*time.Second {
		inStart = max(0, inStruct.introEnd-500*time.Millisecond)
	}
	inWindowEnd = min(inDuration, inStart+inWin)
	return outStart, outWindowEnd, inStart, inWindowEnd
}

// decodeMono22k streams a track segment and produces both 22.05 kHz arithmetic-mean mono PCM
// (matching LinkSeg & ChordMini) and a 50 ms multi-band energy trace in a single pass.
func decodeMono22k(ctx context.Context, s stream, start, span time.Duration) ([]float32, []automixEnergy, error) {
	rate := s.SampleRate()
	if s.Channels() != 2 || rate < 16000 || rate > 192000 {
		return nil, nil, errors.New("unsupported stream format for structure analysis")
	}
	startFrame := start.Nanoseconds() * int64(rate) / int64(time.Second)
	if err := s.SetPosition(startFrame); err != nil {
		return nil, nil, err
	}
	var maxFrames int64
	if span > 0 {
		maxFrames = int64(span.Seconds() * float64(rate))
	} else if total := s.Len(); total > startFrame {
		maxFrames = total - startFrame
	} else {
		maxFrames = int64(10 * 60 * rate)
	}
	mono, energy, _, err := decodeMono22kChunk(ctx, s, maxFrames)
	return mono, energy, err
}

// decodeMono22kChunk reads up to maxFrames sequentially from s's current position without seeking,
// avoiding VBR SetPosition drift or premature EOF errors during progressive streaming.
func decodeMono22kChunk(ctx context.Context, s stream, maxFrames int64) ([]float32, []automixEnergy, bool, error) {
	rate := s.SampleRate()
	if s.Channels() != 2 || rate < 16000 || rate > 192000 {
		return nil, nil, false, errors.New("unsupported stream format for structure analysis")
	}
	const targetRate = 22050
	if maxFrames <= 0 {
		maxFrames = int64(10 * 60 * rate)
	}
	hop := max(1, rate/20) // 50ms energy bin
	lowStep := 1 - math.Exp(-2*math.Pi*180/float64(rate))
	highStep := 1 - math.Exp(-2*math.Pi*2000/float64(rate))
	var low, upper float64
	var sum automixEnergy
	binCount := 0

	ratio := float64(rate) / float64(targetRate)
	mono := make([]float32, 0, int(float64(maxFrames)/ratio)+16)
	var energy []automixEnergy
	buf := make([]float32, 2*4096)
	var totalRead int64
	var srcPos float64
	var prevMono float32
	hasPrev := false
	hitEOF := false

	for totalRead < maxFrames && ctx.Err() == nil {
		want := int(min(int64(len(buf)/2), maxFrames-totalRead)) * 2
		n, err := s.Read(buf[:want])
		frames := n / 2
		for f := range frames {
			l, r := float64(buf[2*f]), float64(buf[2*f+1])
			if math.IsNaN(l) || math.IsInf(l, 0) {
				l = 0
			}
			if math.IsNaN(r) || math.IsInf(r, 0) {
				r = 0
			}
			m := 0.5 * (l + r)
			low += lowStep * (m - low)
			upper += highStep * (m - upper)
			sum.level += m * m
			sum.low += low * low
			sum.high += (m - upper) * (m - upper)
			binCount++
			if binCount == hop {
				inv := 1.0 / float64(hop)
				energy = append(energy, automixEnergy{sum.level * inv, sum.low * inv, sum.high * inv})
				sum, binCount = automixEnergy{}, 0
			}
			curIdx := float64(totalRead + int64(f))
			curMono := float32(m)
			for srcPos <= curIdx {
				if !hasPrev || srcPos >= curIdx {
					mono = append(mono, curMono)
				} else {
					frac := float32(srcPos - (curIdx - 1))
					mono = append(mono, prevMono+frac*(curMono-prevMono))
				}
				srcPos += ratio
			}
			prevMono, hasPrev = curMono, true
		}
		totalRead += int64(frames)
		if err != nil && err != io.EOF {
			return mono, energy, false, err
		}
		if frames == 0 || err == io.EOF {
			hitEOF = true
			break
		}
	}
	return mono, energy, hitEOF, ctx.Err()
}

// analyzeTrackStructure runs LinkSeg-7c over the full track using detected beats (or a uniform
// 0.5s pseudo-beat grid for beatless/rubato tracks) and attaches fade-out and intro-entry markers.
func analyzeTrackStructure(ctx context.Context, engine *demucsEngine, s stream, duration time.Duration, beats []beatEvent) (*structureAnalysis, []automixEnergy) {
	if engine == nil || !engine.structure.Load() || duration <= 0 {
		return nil, nil
	}
	mono, energy, err := decodeMono22k(ctx, s, 0, duration)
	if err != nil || len(mono) < 22050*4 {
		return nil, energy
	}
	var beatSec []float32
	if len(beats) >= 4 {
		beatSec = make([]float32, 0, len(beats))
		for _, b := range beats {
			if b.at >= 0 && b.at <= duration {
				beatSec = append(beatSec, float32(b.at.Seconds()))
			}
		}
	} else {
		// Beatless/rubato fallback: uniform 0.5s pseudo-beat grid so LinkSeg still detects silence/intro/outro.
		for t := 0.0; t < duration.Seconds(); t += 0.5 {
			beatSec = append(beatSec, float32(t))
		}
	}
	res := engine.request(demucsJob{ctx: ctx, rate: 22050, mono: mono, beatTimes: beatSec, structure: true})
	if res.err != nil || res.structureRes == nil {
		return nil, energy
	}
	st := res.structureRes
	st.duration = duration
	st.fadeOutStart, st.silenceStart = detectFadeOut(duration, energy, 0, st)
	st.introEnd = detectIntroEntry(duration, energy, 0, st)
	return st, energy
}
