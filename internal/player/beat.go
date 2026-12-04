package player

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"slices"
	"sort"
	"time"
)

const beatSpan = 10 * time.Second
const (
	automixWindow     = 24 * time.Second // maximum single beat request accepted by the worker
	automixPairWindow = 36 * time.Second // stitched window for long 8–16 bar DJ phrase matching
)

// MetronomeMaxVolume is four times the nominal click level.
const MetronomeMaxVolume = 4

var errBeatUnavailable = errors.New("Beat This is unavailable")

type beatEvent struct {
	at  time.Duration
	bar bool
}

type beatTimeline struct {
	start, end time.Duration
	events     []beatEvent
	tones      []tonalFrame
	chords     []chordFrame
	energy     []automixEnergy
	stems      []automixStem
	structure  *structureAnalysis
}

func (w *demucsWorker) detectBeats(rate int, stereo []float32) ([]int32, error) {
	if !w.rhythm {
		return nil, errBeatUnavailable
	}
	if w.abort != nil {
		defer time.AfterFunc(15*time.Second, w.abort).Stop()
	}
	if err := w.writePCM(uint32(len(stereo)/2)|1<<31, rate, stereo); err != nil {
		return nil, err
	}
	var count int32
	if err := binary.Read(w.output, binary.LittleEndian, &count); err != nil {
		return nil, err
	}
	if count == -1 {
		w.rhythm = false
		return nil, errBeatUnavailable
	}
	if count < 0 || count > 1200 {
		return nil, errors.New("invalid Beat This event count")
	}
	events := make([]int32, count)
	return events, binary.Read(w.output, binary.LittleEndian, events)
}

// detectBeatsSpan runs Beat This over spans up to automixPairWindow by stitching two
// overlapping <=24s worker requests when span exceeds automixWindow, keeping audio and
// downbeats continuous for 8–16 bar long-phrase AutoMix transitions.
func detectBeatsSpan(ctx context.Context, engine *demucsEngine, s stream, start, span time.Duration) (*beatTimeline, []float32, error) {
	if span <= automixWindow {
		return detectBeats(ctx, engine, s, start, span)
	}
	const chunk = 22 * time.Second
	const overlap = 4 * time.Second
	const step = chunk - overlap // 18s step -> 2 chunks cover up to 40s
	firstEnd := start + chunk
	g1, pcm1, err := detectBeats(ctx, engine, s, start, chunk)
	if err != nil {
		return nil, nil, err
	}
	rate := s.SampleRate()
	if rate <= 0 || len(pcm1) == 0 {
		return g1, pcm1, nil
	}
	actual1 := time.Duration(len(pcm1)/2) * time.Second / time.Duration(rate)
	if actual1 < chunk-500*time.Millisecond || start+step >= start+span {
		return g1, pcm1, nil
	}
	start2 := start + step
	span2 := min(chunk, start+span-start2)
	if span2 < 3*time.Second {
		return g1, pcm1, nil
	}
	g2, pcm2, err := detectBeats(ctx, engine, s, start2, span2)
	if err != nil || len(pcm2) == 0 {
		return g1, pcm1, nil
	}
	// Stitch PCM cleanly at start2 (g1 covers [start, start2), g2 covers [start2, end)).
	keepFrames := min(len(pcm1)/2, int(step.Seconds()*float64(rate)))
	mergedPCM := make([]float32, 0, 2*keepFrames+len(pcm2))
	mergedPCM = append(mergedPCM, pcm1[:2*keepFrames]...)
	mergedPCM = append(mergedPCM, pcm2...)

	// Stitch beats cleanly at the midpoint of the overlap [start2, firstEnd) so edge artifacts are discarded.
	cut := start2 + (firstEnd-start2)/2
	events := make([]beatEvent, 0, len(g1.events)+len(g2.events))
	for _, ev := range g1.events {
		if ev.at < cut {
			events = append(events, ev)
		}
	}
	for _, ev := range g2.events {
		if ev.at >= cut && (len(events) == 0 || ev.at-events[len(events)-1].at >= 180*time.Millisecond) {
			events = append(events, ev)
		}
	}
	end := start + time.Duration(len(mergedPCM)/2)*time.Second/time.Duration(rate)
	return &beatTimeline{start: start, end: end, events: events}, mergedPCM, nil
}

func detectBeats(ctx context.Context, engine *demucsEngine, s stream, start, span time.Duration) (*beatTimeline, []float32, error) {
	rate := s.SampleRate()
	if s.Channels() != 2 || rate < 32000 || rate > 192000 || !engine.rhythm.Load() {
		return nil, nil, errBeatUnavailable
	}
	frame := start.Nanoseconds() * int64(rate) / int64(time.Second)
	if err := s.SetPosition(frame); err != nil {
		return nil, nil, err
	}
	pcm := make([]float32, 2*rate*int(span/time.Second))
	count := 0
	for count < len(pcm) && ctx.Err() == nil {
		n, err := s.Read(pcm[count:])
		count += n
		if err != nil && err != io.EOF {
			return nil, nil, err
		}
		if n == 0 || err == io.EOF {
			break
		}
	}
	pcm = pcm[:count-count%2]
	timeline := &beatTimeline{start: start, end: start + time.Duration(len(pcm)/2)*time.Second/time.Duration(rate)}
	if len(pcm) < 2*rate {
		return timeline, nil, ctx.Err()
	}
	if err := inferBeats(ctx, engine, rate, pcm, timeline); err != nil {
		return nil, nil, err
	}
	return timeline, pcm, nil
}

func inferBeats(ctx context.Context, engine *demucsEngine, rate int, pcm []float32, timeline *beatTimeline) error {
	result := engine.request(demucsJob{ctx: ctx, rate: rate, stereo: pcm, beats: true})
	if result.err != nil {
		return result.err
	}
	for _, x := range result.beats {
		bar := x < 0
		if bar {
			x = -x
		}
		at := timeline.start + time.Duration(x-1)*20*time.Millisecond
		if at >= timeline.start && at < timeline.end {
			timeline.events = append(timeline.events, beatEvent{at, bar})
		}
	}
	timeline.events = cleanBeatEvents(timeline.events)
	return nil
}

// cleanBeatEvents removes duplicate and subdivision peaks that can appear when
// a dense drum pattern produces several equally strong onsets around one beat.
// It keeps the model's bar marker when two events land at the same time.
func cleanBeatEvents(events []beatEvent) []beatEvent {
	if len(events) < 3 {
		return events
	}
	clean := make([]beatEvent, 0, len(events))
	for _, event := range events {
		if len(clean) > 0 && event.at-clean[len(clean)-1].at < 40*time.Millisecond {
			clean[len(clean)-1].bar = clean[len(clean)-1].bar || event.bar
			continue
		}
		clean = append(clean, event)
	}
	for changed := true; changed && len(clean) >= 4; {
		changed = false
		for i := 2; i+2 < len(clean); i++ {
			left, right := clean[i].at-clean[i-1].at, clean[i+1].at-clean[i].at
			before, after := clean[i-1].at-clean[i-2].at, clean[i+2].at-clean[i+1].at
			if left < 700*time.Millisecond && right < 700*time.Millisecond &&
				left*10 < before*7 && right*10 < after*7 {
				clean[i-1].bar = clean[i-1].bar || clean[i].bar
				clean = append(clean[:i], clean[i+1:]...)
				changed = true
				break
			}
		}
	}
	return clean
}

func (s *demucsStream) analyzeRhythm(ctx context.Context, duration int64) {
	defer s.engine.release()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	engine := s.engine
	for engine.device.Load() == nil {
		select {
		case <-ctx.Done():
			return
		case <-engine.done:
			return
		case <-tick.C:
		}
	}
	if !engine.rhythm.Load() {
		return
	}
	dl, _ := s.source()
	decoder, err := openShared(dl, duration)
	if err != nil {
		return
	}
	defer decoder.Close()
	rate := time.Duration(s.SampleRate())
	last := time.Duration(-1)
	lastTail := false
	for {
		at := time.Duration(s.position.Load()) * time.Second / rate
		start := max(0, (at+2*time.Second).Truncate(beatSpan)-4*time.Second)
		old := s.rhythm.Load()
		tail := false
		if frames := decoder.Len(); frames > 0 {
			end := time.Duration(frames) * time.Second / rate
			tailStart := max(0, end-automixWindow)
			if end-at <= automixWindow+4*time.Second && (at >= tailStart || old != nil && old.start <= at && old.end > tailStart+3*time.Second) {
				start, tail = tailStart, true
			}
		}
		if (start != last || tail != lastTail) &&
			(decoder.Len() < 0 || start < time.Duration(decoder.Len())*time.Second/rate) {
			span := 18 * time.Second
			if tail {
				span = automixWindow
			}
			window, _, err := detectBeats(ctx, engine, decoder, start, span)
			if err != nil {
				return
			}
			if old != nil && start > last && start+3*time.Second < old.end {
				cut := start + 3*time.Second
				keep := start - 4*time.Second
				if tail {
					keep = start - automixWindow // keep preceding downbeats for the tempo ramp
				}
				events := slices.DeleteFunc(slices.Clone(old.events), func(event beatEvent) bool {
					return event.at < keep || event.at >= cut
				})
				for _, event := range window.events {
					if event.at >= cut && (len(events) == 0 || event.at-events[len(events)-1].at >= 180*time.Millisecond) {
						events = append(events, event)
					}
				}
				window.start, window.events = max(old.start, keep), events
			}
			s.rhythm.Store(window)
			engine.changed()
			last, lastTail = start, tail
		}
		select {
		case <-ctx.Done():
			return
		case <-engine.done:
			return
		case <-tick.C:
		}
	}
}

// analyzeBPMCurve walks the decoder in overlapping windows and publishes a
// complete, low-resolution tempo trace without blocking playback.
func (s *demucsStream) analyzeBPMCurve(ctx context.Context, duration int64) {
	defer s.engine.release()
	for s.engine.device.Load() == nil {
		select {
		case <-ctx.Done():
			return
		case <-s.engine.done:
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
	if !s.engine.rhythm.Load() {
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
	const window = 18 * time.Second
	step := 14 * time.Second
	if length > 6*time.Minute {
		// Bound Beat This work on very long tracks (e.g. live sets or DJ mixes) to ~24 evenly spaced windows.
		step = max(step, length/24)
	}
	// Yield briefly so live rhythm and the initial streaming chord/section chunk run first.
	select {
	case <-ctx.Done():
		return
	case <-s.engine.done:
		return
	case <-time.After(400 * time.Millisecond):
	}
	var events []beatEvent
	for start := time.Duration(0); start < length; start += step {
		if ctx.Err() != nil {
			return
		}
		span := window
		if left := length - start; left < span {
			span = left
		}
		if span < 2*time.Second {
			break
		}
		grid, _, err := detectBeats(ctx, s.engine, decoder, start, span)
		if err != nil {
			return
		}
		for _, event := range grid.events {
			if len(events) == 0 || event.at-events[len(events)-1].at > 50*time.Millisecond {
				events = append(events, event)
			}
		}
		points := bpmPoints(events)
		if len(points) > 0 {
			s.bpmCurve.Store(&bpmCurve{points: points})
			copied := slices.Clone(events)
			s.fullBeats.Store(&copied)
			s.engine.changed()
		}
	}
}

func bpmPoints(events []beatEvent) []BPMPoint {
	raw := make([]BPMPoint, 0, len(events))
	for i := 1; i < len(events); i++ {
		d := events[i].at - events[i-1].at
		if d < 180*time.Millisecond || d > 1500*time.Millisecond {
			continue
		}
		bpm := int(math.Round(60 / d.Seconds()))
		if bpm >= 40 && bpm <= 333 {
			raw = append(raw, BPMPoint{At: events[i].at, BPM: bpm})
		}
	}
	points := make([]BPMPoint, len(raw))
	for i, point := range raw {
		from, to := max(0, i-2), min(len(raw), i+3)
		neighbors := make([]int, 0, to-from)
		for _, neighbor := range raw[from:to] {
			neighbors = append(neighbors, neighbor.BPM)
		}
		slices.Sort(neighbors)
		median := neighbors[len(neighbors)/2]
		if absInt(point.BPM-median) > 36 {
			point.BPM = median
		}
		points[i] = point
	}
	return points
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func (t *beatTimeline) bpm(at time.Duration) int {
	if t == nil || at < t.start || at >= t.end {
		return 0
	}
	var intervals []time.Duration
	first := sort.Search(len(t.events), func(i int) bool { return t.events[i].at >= at-5*time.Second })
	for i := max(1, first); i < len(t.events); i++ {
		event := t.events[i].at
		if event > at+3*time.Second {
			break
		}
		d := event - t.events[i-1].at
		if d >= 180*time.Millisecond && d <= 1500*time.Millisecond {
			intervals = append(intervals, d)
		}
	}
	if len(intervals) < 3 {
		return 0
	}
	slices.Sort(intervals)
	median := intervals[len(intervals)/2]
	// Beat This is quantized to 20 ms. A strict spread check rejects fast
	// tempos after that quantization and also rejects a single missed onset.
	// The cleaned grid and a wider robust band keep those tracks usable while
	// still rejecting unrelated rhythms.
	if intervals[len(intervals)*3/4]-intervals[len(intervals)/4] > median/3 {
		return 0
	}
	return int(math.Round(60 / median.Seconds()))
}

// BPM reports the local tempo near the audio being heard.
func (p *Player) BPM() int {
	if s, ok := p.stream.(*demucsStream); ok {
		return s.rhythm.Load().bpm(p.Position())
	}
	return 0
}

func (p *Player) Metronome() bool { return p.metronome }

func (p *Player) SetMetronome(on bool) {
	p.metronome = on
	p.applyMetronome()
}

func (p *Player) MetronomeVolume() float64 { return p.metronomeVolume }

func (p *Player) SetMetronomeVolume(volume float64) {
	p.metronomeVolume = min(MetronomeMaxVolume, max(0, volume))
	p.applyMetronome()
}

func (p *Player) applyMetronome() {
	if p.watch != nil {
		var gain float64
		if p.metronome {
			gain = p.metronomeVolume
		}
		p.watch.clickGain.Store(math.Float64bits(gain))
		p.watch.clickSound.Store(metronomeSamples[p.MetronomeSound()])
		p.watch.clickEcho.Store(p.metronomeEcho)
	}
}

func (t *beatTimeline) addClicks(pcm []float32, frame int64, rate int, volume float64, sounds ...*metronomeSample) {
	var sound *metronomeSample
	if len(sounds) > 0 {
		sound = sounds[0]
	}
	t.addClicksWithEcho(pcm, frame, rate, volume, sound, false)
}

func (t *beatTimeline) addClicksWithEcho(pcm []float32, frame int64, rate int, volume float64, sound *metronomeSample, echo bool) {
	if t == nil {
		return
	}
	length := int64(rate) * 55 / 1000
	attack := float64(rate) * 0.002
	for _, event := range t.events {
		beat := event.at.Nanoseconds() * int64(rate) / int64(time.Second)
		first, last := max(frame, beat), min(frame+int64(len(pcm)/2), beat+length)
		if first >= last {
			continue
		}
		if sound != nil {
			data := sound.regular
			if event.bar {
				data = sound.accent
			}
			frames := int64(len(data) / 2)
			delay := int64(0)
			if echo {
				delay = int64(sound.rate) * 90 / 1000
			}
			first, last := max(frame, beat), min(frame+int64(len(pcm)/2), beat+(frames+delay)*int64(rate)/int64(sound.rate))
			for f := first; f < last; f++ {
				sampleFrame := (f - beat) * int64(sound.rate) / int64(rate)
				left, right := float32(0), float32(0)
				if sampleFrame >= 0 && sampleFrame < frames {
					left, right = data[2*sampleFrame], data[2*sampleFrame+1]
				}
				if echo && sampleFrame >= delay {
					echoFrame := sampleFrame - delay
					if echoFrame < frames {
						left += 0.28 * data[2*echoFrame]
						right += 0.28 * data[2*echoFrame+1]
					}
				}
				gain := float32(0.22 * volume)
				i := 2 * (f - frame)
				// Keep the metronome on its own gain path. Adding the sample
				// leaves the music unchanged and preserves the full tail.
				pcm[i] = max(-1, min(1, pcm[i]+left*gain))
				pcm[i+1] = max(-1, min(1, pcm[i+1]+right*gain))
			}
			continue
		}
		frequency, gain := 1600.0, 0.19
		if event.bar {
			frequency, gain = 2350, 0.24
		}
		gain *= volume
		for f := first; f < last; f++ {
			offset := float64(f - beat)
			mix := float32(gain * min(1, offset/attack) * (1 - offset/float64(length)))
			click := mix * float32(math.Sin(2*math.Pi*frequency*offset/float64(rate)))
			i := 2 * (f - frame)
			pcm[i] = pcm[i]*(1-mix) + click
			pcm[i+1] = pcm[i+1]*(1-mix) + click
		}
	}
}
