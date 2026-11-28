package player

import (
	"math"
	"slices"
	"testing"
	"time"
)

// Rendering a metronome tick in two decoder reads matches rendering it in one read.
func TestMetronomeClickCrossesDecoderBlocks(t *testing.T) {
	grid := &beatTimeline{events: []beatEvent{{at: time.Second, bar: true}}}
	const rate = 48000
	whole, split := make([]float32, 4000), make([]float32, 4000)
	grid.addClicks(whole, rate-100, rate, 1)
	grid.addClicks(split[:802], rate-100, rate, 1)
	grid.addClicks(split[802:], rate-100+401, rate, 1)
	if !slices.Equal(whole, split) || slices.ContainsFunc(whole[:200], func(v float32) bool { return v != 0 }) ||
		!slices.ContainsFunc(whole[200:], func(v float32) bool { return v != 0 }) {
		t.Fatal("metronome lost its source-frame alignment across the decoder boundary")
	}
}

// BPM points convert Beat This beat intervals into a bounded local tempo curve.
func TestBPMPoints(t *testing.T) {
	events := make([]beatEvent, 0, 5)
	for i := 0; i < 5; i++ {
		events = append(events, beatEvent{at: time.Duration(i) * 500 * time.Millisecond})
	}
	points := bpmPoints(events)
	if len(points) != 4 || points[0].BPM != 120 || points[3].At != 2*time.Second {
		t.Fatalf("bpm points = %#v", points)
	}
	// A single half-beat decision during a tempo change must not become a
	// vertical spike in the curve.
	events = []beatEvent{
		{at: 0}, {at: 500 * time.Millisecond}, {at: 750 * time.Millisecond},
		{at: 1250 * time.Millisecond}, {at: 1750 * time.Millisecond},
	}
	points = bpmPoints(events)
	if points[1].BPM != 120 {
		t.Fatalf("isolated tempo outlier was not smoothed: %#v", points)
	}
}

// Dense drum onsets between two beats are removed before the metronome is scheduled.
func TestCleanBeatEventsRemovesSubdivision(t *testing.T) {
	events := []beatEvent{
		{at: 0, bar: true},
		{at: 500 * time.Millisecond},
		{at: 750 * time.Millisecond},
		{at: 1000 * time.Millisecond},
		{at: 1500 * time.Millisecond},
	}
	clean := cleanBeatEvents(events)
	if len(clean) != 4 || clean[1].at != 500*time.Millisecond || clean[2].at != time.Second {
		t.Fatalf("cleaned events = %#v", clean)
	}
}

// A fast grid with one quantization-sized interval still reports its local BPM.
func TestBPMAcceptsFastQuantizedGrid(t *testing.T) {
	timeline := &beatTimeline{start: 0, end: 4 * time.Second}
	for _, at := range []time.Duration{0, 200 * time.Millisecond, 400 * time.Millisecond, 650 * time.Millisecond, 850 * time.Millisecond, 1050 * time.Millisecond} {
		timeline.events = append(timeline.events, beatEvent{at: at})
	}
	if bpm := timeline.bpm(800 * time.Millisecond); bpm < 270 || bpm > 315 {
		t.Fatalf("fast grid BPM = %d", bpm)
	}
}

// Changing click gain takes effect on the playing stream, and muting leaves the music untouched.
func TestMetronomeVolumeOnPlayingStream(t *testing.T) {
	music := make([]float32, 2*48000*60/1000)
	for i := range music {
		music[i] = 0.8
	}
	s := &demucsStream{}
	s.rhythm.Store(&beatTimeline{events: []beatEvent{{bar: true}}})
	p := New(func(func()) {})
	p.watch = &watched{stream: &dolbyTestStream{samples: music}, rhythm: s, now: p.now}
	read := func() []float32 {
		t.Helper()
		if err := p.watch.SetPosition(0); err != nil {
			t.Fatal(err)
		}
		pcm := make([]float32, len(music))
		if n, _ := p.watch.Read(pcm); n != len(pcm) {
			t.Fatalf("read %d samples, want %d", n, len(pcm))
		}
		return pcm
	}

	p.SetMetronome(true)
	original := read()
	p.SetMetronomeVolume(MetronomeMaxVolume)
	boosted := read()
	var peak float32
	for i, sample := range music {
		want := sample + MetronomeMaxVolume*(original[i]-sample)
		if math.Abs(float64(boosted[i]-want)) > 1e-6 || math.Abs(float64(boosted[i])) > 1 {
			t.Fatalf("boosted sample %d = %v, want %v at %dx gain", i, boosted[i], want, MetronomeMaxVolume)
		}
		peak = max(peak, sample-boosted[i])
	}
	if peak < 1.4 {
		t.Fatalf("boosted click barely breaks through loud music: peak difference %v", peak)
	}
	p.SetMetronomeVolume(0)
	if !slices.Equal(read(), music) {
		t.Fatal("muting the metronome changed the music")
	}
	p.SetMetronome(false)
	p.SetMetronomeVolume(MetronomeMaxVolume)
	if !slices.Equal(read(), music) {
		t.Fatal("changing gain turned the metronome back on")
	}
}
