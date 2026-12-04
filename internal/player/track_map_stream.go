package player

import (
	"context"
	"slices"
	"time"
)

const (
	streamSampleRate         = 22050
	streamChunkDuration      = 24 * time.Second
	streamChunkOverlap       = 2 * time.Second
	streamChunkTrimMargin    = 1 * time.Second
	streamLongTrackThreshold = 8 * time.Minute
	streamLongChordAhead     = 56 * time.Second
	streamLongQuickSection   = 36 * time.Second
	streamLongSectionWindow  = 180 * time.Second
	streamLongSectionBehind  = 45 * time.Second
	streamLongSectionGuard   = 10 * time.Second
)

type timeRange struct {
	start, end time.Duration
}

func addTimeRange(ranges []timeRange, start, end time.Duration) []timeRange {
	if end <= start {
		return ranges
	}
	out := append(slices.Clone(ranges), timeRange{start: start, end: end})
	slices.SortFunc(out, func(a, b timeRange) int {
		if a.start < b.start {
			return -1
		}
		if a.start > b.start {
			return 1
		}
		if a.end < b.end {
			return -1
		}
		if a.end > b.end {
			return 1
		}
		return 0
	})
	merged := out[:0]
	for _, r := range out {
		if len(merged) > 0 && r.start <= merged[len(merged)-1].end {
			if r.end > merged[len(merged)-1].end {
				merged[len(merged)-1].end = r.end
			}
			continue
		}
		merged = append(merged, r)
	}
	return merged
}

func rangeCovers(ranges []timeRange, at time.Duration) bool {
	for _, r := range ranges {
		if at >= r.start && at < r.end {
			return true
		}
		if r.start > at {
			break
		}
	}
	return false
}

// nextUncoveredRange returns the first gap inside [wantStart, wantEnd) not covered by ranges.
func nextUncoveredRange(ranges []timeRange, wantStart, wantEnd time.Duration) (time.Duration, time.Duration, bool) {
	if wantEnd <= wantStart {
		return 0, 0, false
	}
	cur := wantStart
	for _, r := range ranges {
		if r.end <= cur {
			continue
		}
		if r.start >= wantEnd {
			break
		}
		if r.start > cur {
			return cur, min(r.start, wantEnd), true
		}
		if r.end > cur {
			cur = r.end
			if cur >= wantEnd {
				return 0, 0, false
			}
		}
	}
	if cur < wantEnd {
		return cur, wantEnd, true
	}
	return 0, 0, false
}

// mergeTrackChords replaces existing chord spans inside [rangeStart, rangeEnd) with incoming,
// keeping analyzed chords outside the range intact and coalescing identical neighbors.
func mergeTrackChords(existing, incoming []TrackChord, rangeStart, rangeEnd time.Duration) []TrackChord {
	if rangeEnd <= rangeStart {
		return slices.Clone(existing)
	}
	out := make([]TrackChord, 0, len(existing)+len(incoming)+2)
	for _, ch := range existing {
		if ch.End <= rangeStart || ch.Start >= rangeEnd {
			out = append(out, ch)
			continue
		}
		if ch.Start < rangeStart {
			left := ch
			left.End = rangeStart
			out = append(out, left)
		}
		if ch.End > rangeEnd {
			right := ch
			right.Start = rangeEnd
			out = append(out, right)
		}
	}
	for _, ch := range incoming {
		s := max(ch.Start, rangeStart)
		e := min(ch.End, rangeEnd)
		if e <= s || ch.Name == "" {
			continue
		}
		ch.Start, ch.End = s, e
		out = append(out, ch)
	}
	slices.SortFunc(out, func(a, b TrackChord) int {
		if a.Start < b.Start {
			return -1
		}
		if a.Start > b.Start {
			return 1
		}
		return 0
	})
	merged := out[:0]
	for _, ch := range out {
		if len(merged) > 0 && merged[len(merged)-1].Name == ch.Name && ch.Start-merged[len(merged)-1].End <= chordFrameDuration {
			if ch.End > merged[len(merged)-1].End {
				merged[len(merged)-1].End = ch.End
			}
			continue
		}
		merged = append(merged, ch)
	}
	return slices.Clone(merged)
}

// mergeTrackSections replaces existing section spans inside [rangeStart, rangeEnd) with incoming,
// preserving sections outside the range and coalescing adjacent identical kinds.
func mergeTrackSections(existing, incoming []TrackSection, rangeStart, rangeEnd time.Duration) []TrackSection {
	if rangeEnd <= rangeStart {
		return slices.Clone(existing)
	}
	out := make([]TrackSection, 0, len(existing)+len(incoming)+2)
	for _, sec := range existing {
		if sec.End <= rangeStart || sec.Start >= rangeEnd {
			out = append(out, sec)
			continue
		}
		if sec.Start < rangeStart {
			left := sec
			left.End = rangeStart
			out = append(out, left)
		}
		if sec.End > rangeEnd {
			right := sec
			right.Start = rangeEnd
			out = append(out, right)
		}
	}
	for _, sec := range incoming {
		s := max(sec.Start, rangeStart)
		e := min(sec.End, rangeEnd)
		if e <= s || sec.Kind == SectionSilence || sec.Label == "" {
			continue
		}
		sec.Start, sec.End = s, e
		out = append(out, sec)
	}
	slices.SortFunc(out, func(a, b TrackSection) int {
		if a.Start < b.Start {
			return -1
		}
		if a.Start > b.Start {
			return 1
		}
		return 0
	})
	merged := out[:0]
	for _, sec := range out {
		if len(merged) > 0 && merged[len(merged)-1].Kind == sec.Kind && sec.Start <= merged[len(merged)-1].End+50*time.Millisecond {
			if sec.End > merged[len(merged)-1].End {
				merged[len(merged)-1].End = sec.End
			}
			continue
		}
		merged = append(merged, sec)
	}
	return slices.Clone(merged)
}

// streamingBeatGrid builds a window-local monotonic beat grid (in seconds from winStart)
// combining already-detected beats with the track's estimated beat period for unscanned regions.
func streamingBeatGrid(beats []beatEvent, winStart, winLen time.Duration) []float32 {
	if winLen <= 0 {
		return nil
	}
	winEnd := winStart + winLen
	step := 0.5
	if len(beats) >= 2 {
		intervals := make([]float64, 0, len(beats)-1)
		for i := 1; i < len(beats); i++ {
			d := (beats[i].at - beats[i-1].at).Seconds()
			if d >= 0.25 && d <= 1.2 {
				intervals = append(intervals, d)
			}
		}
		if len(intervals) > 0 {
			slices.Sort(intervals)
			step = min(0.9, max(0.3, intervals[len(intervals)/2]))
		}
	}
	var inWindow []float64
	for _, b := range beats {
		if b.at >= winStart && b.at <= winEnd {
			t := (b.at - winStart).Seconds()
			if len(inWindow) == 0 || t-inWindow[len(inWindow)-1] >= 0.15 {
				inWindow = append(inWindow, t)
			}
		}
	}
	totalSec := winLen.Seconds()
	var grid []float32
	if len(inWindow) == 0 {
		for t := 0.0; t < totalSec; t += step {
			grid = append(grid, float32(t))
		}
		return grid
	}
	// Backfill before first detected beat in the window if needed.
	if inWindow[0] > step*1.2 {
		var pre []float64
		for t := inWindow[0] - step; t >= 0; t -= step {
			pre = append(pre, t)
		}
		for i := len(pre) - 1; i >= 0; i-- {
			grid = append(grid, float32(pre[i]))
		}
	}
	for _, t := range inWindow {
		grid = append(grid, float32(t))
	}
	// Forward-fill beyond last detected beat in the window so LinkSeg covers the entire window.
	for t := inWindow[len(inWindow)-1] + step; t < totalSec; t += step {
		grid = append(grid, float32(t))
	}
	return grid
}

func (s *demucsStream) collectKnownBeats() []beatEvent {
	if full := s.fullBeats.Load(); full != nil && len(*full) > 0 {
		return *full
	}
	if r := s.rhythm.Load(); r != nil && len(r.events) > 0 {
		return r.events
	}
	return nil
}

func (s *demucsStream) runChordChunk(ctx context.Context, mono []float32, chunkStart, trimStart, trimEnd time.Duration) []TrackChord {
	if !s.engine.chord.Load() || len(mono) < streamSampleRate {
		return nil
	}
	res := s.engine.request(demucsJob{ctx: ctx, rate: streamSampleRate, mono: mono, chord: true})
	if res.err != nil || len(res.chordRes) == 0 {
		return nil
	}
	frames := make([]chordFrame, 0, len(res.chordRes))
	for _, f := range res.chordRes {
		f.at += chunkStart
		if f.at+chordFrameDuration <= trimStart || f.at >= trimEnd {
			continue
		}
		frames = append(frames, f)
	}
	return mergeChordFrames(frames, trimEnd)
}

func (s *demucsStream) runStructureWindow(ctx context.Context, mono []float32, energy []automixEnergy, winStart, winLen time.Duration, fullTrack bool) ([]TrackSection, *structureAnalysis) {
	if !s.engine.structure.Load() || len(mono) < streamSampleRate*4 || winLen < 4*time.Second {
		return nil, nil
	}
	beats := streamingBeatGrid(s.collectKnownBeats(), winStart, winLen)
	if len(beats) < 4 {
		return nil, nil
	}
	res := s.engine.request(demucsJob{ctx: ctx, rate: streamSampleRate, mono: mono, beatTimes: beats, structure: true})
	if res.err != nil || res.structureRes == nil {
		return nil, nil
	}
	st := res.structureRes
	st.duration = winLen
	if fullTrack && len(energy) > 0 {
		st.fadeOutStart, st.silenceStart = detectFadeOut(winLen, energy, 0, st)
		st.introEnd = detectIntroEntry(winLen, energy, 0, st)
	}
	secs := buildTrackSectionsWithAudio(st, energy)
	if winStart > 0 {
		for i := range secs {
			secs[i].Start += winStart
			secs[i].End += winStart
		}
	}
	if fullTrack {
		return secs, st
	}
	return secs, nil
}

// analyzeTrackMap streams ChordNet and LinkSeg-9c progressively so sections and live chords
// appear within ~1 second of playback start and scale to arbitrarily long tracks.
func (s *demucsStream) analyzeTrackMap(ctx context.Context, duration int64) {
	defer s.engine.release()
	for s.engine.device.Load() == nil {
		select {
		case <-ctx.Done():
			return
		case <-s.engine.done:
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
	if !s.engine.structure.Load() && !s.engine.chord.Load() {
		return
	}
	dl, _ := s.source()
	decoder, err := openShared(dl, duration)
	if err != nil {
		return
	}
	defer decoder.Close()

	rate := time.Duration(s.SampleRate())
	length := time.Duration(duration) * time.Millisecond
	if frames := decoder.Len(); frames > 0 {
		length = time.Duration(frames) * time.Second / rate
	}
	if length < 4*time.Second {
		return
	}

	if length > streamLongTrackThreshold {
		s.analyzeLongTrackMapStreaming(ctx, decoder, length, rate)
		return
	}
	s.analyzeNormalTrackMapStreaming(ctx, decoder, length, rate)
}

func (s *demucsStream) publishTrackMap(sections []TrackSection, chords []TrackChord, fullStruct *structureAnalysis) {
	s.trackMap.Store(&trackAnalysisMap{
		sections:  sections,
		chords:    chords,
		structure: fullStruct,
	})
	s.engine.changed()
}

// analyzeNormalTrackMapStreaming decodes a normal-length track (<= 8 min) sequentially without
// repeated VBR seeks, publishing chords on every 24s chunk (~0.3s latency), refining LinkSeg-9c
// progressively across milestones, and guaranteeing a final full-track structure pass at EOF.
func (s *demucsStream) analyzeNormalTrackMapStreaming(ctx context.Context, decoder stream, length, rate time.Duration) {
	var (
		fullMono    []float32
		fullEnergy  []automixEnergy
		sections    []TrackSection
		chords      []TrackChord
		seekCovered []timeRange
		scannedEnd  time.Duration
	)
	currentPos := func() time.Duration {
		return time.Duration(s.position.Load()) * time.Second / rate
	}
	if err := decoder.SetPosition(0); err != nil {
		return
	}
	seqSynced := true
	milestones := [...]time.Duration{
		24 * time.Second,
		72 * time.Second,
		144 * time.Second,
		240 * time.Second,
		360 * time.Second,
	}
	nextMilestone := 0

	for ctx.Err() == nil {
		// If the listener jumped well ahead of the sequential scan, prioritize a quick window at the playhead.
		at := currentPos()
		if at > scannedEnd+4*time.Second && at < length-time.Second && !rangeCovers(seekCovered, at) {
			jStart := max(time.Duration(0), at-streamChunkOverlap)
			jEnd := min(length, jStart+streamChunkDuration)
			seqSynced = false
			if jMono, jEnergy, err := decodeMono22k(ctx, decoder, jStart, jEnd-jStart); err == nil && len(jMono) >= streamSampleRate {
				actualEnd := min(length, jStart+time.Duration(len(jMono))*time.Second/streamSampleRate)
				if ch := s.runChordChunk(ctx, jMono, jStart, jStart, actualEnd); len(ch) > 0 {
					chords = mergeTrackChords(chords, ch, jStart, actualEnd)
					s.publishTrackMap(sections, chords, nil)
				}
				if len(jMono) >= streamSampleRate*4 {
					if secs, _ := s.runStructureWindow(ctx, jMono, jEnergy, jStart, actualEnd-jStart, false); len(secs) > 0 {
						sections = mergeTrackSections(sections, secs, jStart, actualEnd)
						s.publishTrackMap(sections, chords, nil)
					}
				}
				seekCovered = addTimeRange(seekCovered, jStart, actualEnd)
			}
		}

		if !seqSynced {
			seekFrame := scannedEnd.Nanoseconds() * int64(decoder.SampleRate()) / int64(time.Second)
			if err := decoder.SetPosition(seekFrame); err != nil {
				break
			}
			seqSynced = true
		}

		chunkFrames := int64(streamChunkDuration.Seconds() * float64(decoder.SampleRate()))
		chunkMono, chunkEnergy, hitEOF, err := decodeMono22kChunk(ctx, decoder, chunkFrames)
		if ctx.Err() != nil {
			return
		}
		if len(chunkMono) > 0 {
			chunkStart := scannedEnd
			chunkActualDur := time.Duration(len(chunkMono)) * time.Second / streamSampleRate
			chunkEnd := chunkStart + chunkActualDur

			// Build overlap slice from the tail of fullMono + new chunk for artifact-free chunked ChordNet.
			overlapSamples := min(len(fullMono), int(streamChunkOverlap/time.Second)*streamSampleRate)
			chordInput := chunkMono
			chordInputStart := chunkStart
			trimStart := chunkStart
			if overlapSamples > 0 {
				chordInput = make([]float32, overlapSamples+len(chunkMono))
				copy(chordInput, fullMono[len(fullMono)-overlapSamples:])
				copy(chordInput[overlapSamples:], chunkMono)
				chordInputStart = max(time.Duration(0), chunkStart-time.Duration(overlapSamples)*time.Second/streamSampleRate)
				// Refine the trailing 1s of the previous chunk now that it has right-hand context.
				trimStart = chordInputStart + streamChunkTrimMargin
			}
			trimEnd := chunkEnd

			fullMono = append(fullMono, chunkMono...)
			fullEnergy = append(fullEnergy, chunkEnergy...)
			scannedEnd = chunkEnd

			if ch := s.runChordChunk(ctx, chordInput, chordInputStart, trimStart, trimEnd); len(ch) > 0 {
				chords = mergeTrackChords(chords, ch, trimStart, trimEnd)
				s.publishTrackMap(sections, chords, nil)
			}

			actualTotal := time.Duration(len(fullMono)) * time.Second / streamSampleRate
			hitMilestone := false
			for nextMilestone < len(milestones) && actualTotal >= milestones[nextMilestone] {
				hitMilestone = true
				nextMilestone++
			}
			if !hitEOF && hitMilestone && ctx.Err() == nil && actualTotal >= 4*time.Second {
				if secs, _ := s.runStructureWindow(ctx, fullMono, fullEnergy, 0, actualTotal, false); len(secs) > 0 {
					sections = mergeTrackSections(sections, secs, 0, actualTotal)
					s.publishTrackMap(sections, chords, nil)
				}
			}
		}

		if err != nil || hitEOF || scannedEnd >= length+2*time.Second || len(chunkMono) == 0 {
			break
		}
	}

	// Guaranteed final full-track LinkSeg-9c pass so tracks never stay stuck at a mid-song milestone.
	actualTotal := time.Duration(len(fullMono)) * time.Second / streamSampleRate
	if ctx.Err() == nil && actualTotal >= 4*time.Second {
		if secs, fullSt := s.runStructureWindow(ctx, fullMono, fullEnergy, 0, actualTotal, true); len(secs) > 0 {
			// If metadata duration is slightly longer than decoded audio (common in MP3/AAC),
			// extend the final section cleanly to the bar end so no blank gap appears at the tail.
			if length > actualTotal && length-actualTotal <= 5*time.Second {
				secs[len(secs)-1].End = length
			}
			sections = secs
			s.publishTrackMap(sections, chords, fullSt)
		}
	}
}

// analyzeLongTrackMapStreaming uses playhead-guided sliding windows for very long tracks (> 8 min),
// keeping CPU and RAM bounded while delivering instant chords and sections around any seek position.
func (s *demucsStream) analyzeLongTrackMapStreaming(ctx context.Context, decoder stream, length, rate time.Duration) {
	var (
		sections        []TrackSection
		chords          []TrackChord
		coveredChords   []timeRange
		coveredSections []timeRange
	)
	currentPos := func() time.Duration {
		return min(length, max(time.Duration(0), time.Duration(s.position.Load())*time.Second/rate))
	}

	tick := time.NewTicker(400 * time.Millisecond)
	defer tick.Stop()

	for ctx.Err() == nil {
		didWork := false
		at := currentPos()

		// 1. Keep ~1 minute of chords ready ahead of the playhead in fast 24s chunks.
		if s.engine.chord.Load() {
			wantStart := max(time.Duration(0), at-streamChunkOverlap)
			wantEnd := min(length, at+streamLongChordAhead)
			if gapStart, gapEnd, ok := nextUncoveredRange(coveredChords, wantStart, wantEnd); ok {
				cEnd := min(length, min(gapEnd, gapStart+streamChunkDuration))
				if cEnd-gapStart < 6*time.Second && gapStart+streamChunkDuration <= length {
					cEnd = min(length, gapStart+streamChunkDuration)
				}
				decStart := max(time.Duration(0), gapStart-streamChunkOverlap)
				decEnd := min(length, cEnd+streamChunkOverlap)
				if mono, _, err := decodeMono22k(ctx, decoder, decStart, decEnd-decStart); err == nil && len(mono) >= streamSampleRate {
					actualEnd := min(length, decStart+time.Duration(len(mono))*time.Second/streamSampleRate)
					trimEnd := min(cEnd, actualEnd)
					if ch := s.runChordChunk(ctx, mono, decStart, gapStart, trimEnd); len(ch) > 0 {
						chords = mergeTrackChords(chords, ch, gapStart, trimEnd)
						s.publishTrackMap(sections, chords, nil)
					}
					coveredChords = addTimeRange(coveredChords, gapStart, max(gapStart+time.Second, trimEnd))
					didWork = true
				}
			}
		}

		// 2. Keep structural sections ready around the playhead: fast 36s first pass, then 180s context window.
		if s.engine.structure.Load() && ctx.Err() == nil && !rangeCovers(coveredSections, at) {
			hasAnyAt := false
			for _, sec := range sections {
				if at >= sec.Start && at < sec.End {
					hasAnyAt = true
					break
				}
			}
			if !hasAnyAt {
				qStart := max(time.Duration(0), at-6*time.Second)
				qEnd := min(length, qStart+streamLongQuickSection)
				if qEnd-qStart >= 4*time.Second {
					if mono, energy, err := decodeMono22k(ctx, decoder, qStart, qEnd-qStart); err == nil && len(mono) >= streamSampleRate*4 {
						actualLen := time.Duration(len(mono)) * time.Second / streamSampleRate
						if secs, _ := s.runStructureWindow(ctx, mono, energy, qStart, actualLen, false); len(secs) > 0 {
							sections = mergeTrackSections(sections, secs, qStart, qStart+actualLen)
							s.publishTrackMap(sections, chords, nil)
						}
					}
				}
			}
			// Refine with a full 3-minute structural context window centered around the playhead.
			wStart := max(time.Duration(0), at-streamLongSectionBehind)
			wEnd := min(length, wStart+streamLongSectionWindow)
			if wEnd-wStart < streamLongSectionWindow && wStart > 0 {
				wStart = max(time.Duration(0), wEnd-streamLongSectionWindow)
			}
			if wEnd-wStart >= 4*time.Second && ctx.Err() == nil {
				if mono, energy, err := decodeMono22k(ctx, decoder, wStart, wEnd-wStart); err == nil && len(mono) >= streamSampleRate*4 {
					actualLen := time.Duration(len(mono)) * time.Second / streamSampleRate
					actualEnd := min(length, wStart+actualLen)
					if secs, _ := s.runStructureWindow(ctx, mono, energy, wStart, actualLen, false); len(secs) > 0 {
						sections = mergeTrackSections(sections, secs, wStart, actualEnd)
						s.publishTrackMap(sections, chords, nil)
					}
					covStart := wStart + streamLongSectionGuard
					if wStart == 0 {
						covStart = 0
					}
					covEnd := actualEnd - streamLongSectionGuard
					if actualEnd >= length-time.Second {
						covEnd = length
					}
					if covEnd <= covStart {
						covStart, covEnd = wStart, actualEnd
					}
					coveredSections = addTimeRange(coveredSections, covStart, covEnd)
					didWork = true
				}
			}
		}

		if didWork {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-s.engine.done:
			return
		case <-tick.C:
		}
	}
}
