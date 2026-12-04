package player

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"math"
	"testing"
)

// Optional stem analysis cannot jump ahead of an already waiting playback block.
func TestDemucsPrioritizesWaitingPlayback(t *testing.T) {
	engine := demucsEngine{jobs: make(chan demucsJob, 1), analysisJobs: make(chan demucsJob, 1)}
	engine.analysisJobs <- demucsJob{analysis: true}
	engine.jobs <- demucsJob{}
	if job, ok := engine.nextJob(t.Context()); !ok || job.analysis {
		t.Fatal("took analysis ahead of playback")
	}
	if job, ok := engine.nextJob(t.Context()); !ok || !job.analysis {
		t.Fatal("analysis did not resume after playback")
	}
}

// Preparing starts one worker before audio arrives, and auto keeps its CPU fallback for later tracks.
func TestDemucsEngineReusesFallbackAcrossRates(t *testing.T) {
	const frames = 3
	var cpuInput bytes.Buffer
	started := make(chan DemucsMode, 4)
	e := newDemucsEngine(t.Context(), DemucsAuto, func(_ context.Context, mode DemucsMode) (*demucsWorker, error) {
		started <- mode
		if mode == DemucsAuto {
			return &demucsWorker{device: DemucsCUDA, input: io.Discard, output: bytes.NewReader(nil), Close: func() {}}, nil
		}
		output := bytes.NewReader(make([]byte, 2*frames*demucsFrameSamples*4))
		return &demucsWorker{device: DemucsCPU, input: &cpuInput, output: output, Close: func() {}}, nil
	}, func() {})
	defer e.release()

	select {
	case mode := <-started:
		if mode != DemucsAuto {
			t.Fatalf("first startup used %q", mode)
		}
	case <-t.Context().Done():
		t.Fatal("nothing prewarmed")
	}
	for _, rate := range []int{48000, 44100} {
		ctx, cancel := context.WithCancel(t.Context())
		result := e.render(ctx, rate, make([]float32, frames*2))
		cancel()
		if result.err != nil || len(result.bed) != frames*demucsFrameSamples ||
			result.stats == nil || result.stats.device != DemucsCPU || e.status().Device != DemucsCPU {
			t.Fatalf("%d Hz: bed length %d, status %+v, error %v", rate, len(result.bed), e.status(), result.err)
		}
	}
	if mode := <-started; mode != DemucsCPU || len(started) != 0 {
		t.Fatalf("expected one CPU fallback, got %q and %d more startups", mode, len(started))
	}
	if b := cpuInput.Bytes(); binary.LittleEndian.Uint32(b[4:]) != 48000 || binary.LittleEndian.Uint32(b[8+frames*8+4:]) != 44100 {
		t.Fatal("the resident worker did not receive the two different sample rates")
	}
}

// Adjusting each stem must change its front and surround contributions without moving the other stems.
func TestDemucsMixKeepsStemPlacement(t *testing.T) {
	const fold = 0.70710678
	voice := [atmosPCMChannels]float32{0.23 - fold*0.18, 0.16 - fold*0.18, 0.18}
	drums := [atmosPCMChannels]float32{
		0.11 - fold*(0.03+0.07), 0.19 - fold*(-0.02+0.04), 0, 0,
		0.03, -0.02, 0, 0, 0.07, 0.04,
	}
	bass := [atmosPCMChannels]float32{0.1, 0.14}
	other := [atmosPCMChannels]float32{0.12, 0.16, 0, 0, 0, 0, 0.05, 0.04, -0.01, 0.03}
	stems := [4][atmosPCMChannels]float32{demucsVocals: voice, demucsDrums: drums, demucsBass: bass, demucsOther: other}
	var packet [demucsFrameSamples]float32
	for _, stem := range stems {
		for ch, sample := range stem {
			packet[ch] += sample
		}
	}
	copy(packet[atmosPCMChannels:], []float32{0.23, 0.16, 0.11, 0.19, 0.1, 0.14, 0.07, 0.04})
	for i, stem := range stems {
		var gains demucsGains
		gains[i] = -0.5
		var out [atmosPCMChannels]float32
		mixDemucsFrame(out[:], packet[:], 1, gains)
		for ch, got := range out {
			if want := packet[ch] - 0.5*stem[ch]; math.Abs(float64(got-want)) > 1e-6 {
				t.Errorf("stem %d, channel %d: got %g, want %g", i, ch, got, want)
			}
		}
	}
}

// The direct mix preserves the original stereo at unity, cancels worker-scaled stems cleanly when muted, and adjusts each stem independently.
func TestDemucsStereoMixPreservesChannelsAndResidual(t *testing.T) {
	vocals := [2]float32{0.2, -0.1}
	drums := [2]float32{0.1, 0.2}
	bass := [2]float32{0.1, -0.1}
	other := [2]float32{0.2, -0.4}
	original := [2]float32{
		vocals[0] + drums[0] + bass[0] + other[0],
		vocals[1] + drums[1] + bass[1] + other[1],
	}
	var packet [demucsFrameSamples]float32
	packet[2], packet[4], packet[8] = 0.9, -0.9, 0.9
	for ch := range 2 {
		packet[10+ch] = demucsBedGain * vocals[ch]
		packet[12+ch] = demucsBedGain * drums[ch]
		packet[14+ch] = demucsBedGain * bass[ch]
	}
	out := original
	mixDemucsStereo(out[:], packet[:], 1, demucsGains{})
	if out != original {
		t.Fatalf("unity mix = %v, want %v", out, original)
	}
	out = original
	mixDemucsStereo(out[:], packet[:], 1, demucsGains{demucsVocals: -0.5, demucsOther: -0.25})
	if math.Abs(float64(out[0]-0.45)) > 1e-6 || math.Abs(float64(out[1]+0.25)) > 1e-6 {
		t.Fatalf("adjusted mix = %v, want [0.45 -0.25]", out)
	}
	// Muting vocals alone must leave zero vocal leak despite the worker's 0.94 bed scaling.
	out = original
	mixDemucsStereo(out[:], packet[:], 1, demucsGains{demucsVocals: -1})
	wantNoVocals := [2]float32{drums[0] + bass[0] + other[0], drums[1] + bass[1] + other[1]}
	if math.Abs(float64(out[0]-wantNoVocals[0])) > 1e-6 || math.Abs(float64(out[1]-wantNoVocals[1])) > 1e-6 {
		t.Fatalf("muted vocals = %v, want %v", out, wantNoVocals)
	}
	// Soloing vocals (muting drums, bass, and other) restores vocals at unity.
	out = original
	mixDemucsStereo(out[:], packet[:], 1, demucsGains{demucsDrums: -1, demucsBass: -1, demucsOther: -1})
	if math.Abs(float64(out[0]-vocals[0])) > 1e-6 || math.Abs(float64(out[1]-vocals[1])) > 1e-6 {
		t.Fatalf("solo vocals = %v, want %v", out, vocals)
	}
	// Muting all four stems produces exact silence.
	out = original
	mixDemucsStereo(out[:], packet[:], 1, demucsGains{-1, -1, -1, -1})
	if out != [2]float32{0, 0} {
		t.Fatalf("all stems muted = %v, want [0 0]", out)
	}
}

// Stem values at or below DemucsMuteGain map to exact silence (-1 offset), while dB values keep their gain curve.
func TestDemucsGainsMuteAtMinimum(t *testing.T) {
	p := &Player{DemucsMix: func() DemucsMix {
		return DemucsMix{Vocals: DemucsMuteGain, Drums: DemucsMinGain, Bass: 0, Other: DemucsMaxGain}
	}}
	g := p.demucsGains()
	if g[demucsVocals] != -1 {
		t.Fatalf("muted vocals offset = %g, want -1", g[demucsVocals])
	}
	if want := float32(math.Pow(10, DemucsMinGain/20.0) - 1); math.Abs(float64(g[demucsDrums]-want)) > 1e-6 {
		t.Fatalf("min gain drums offset = %g, want %g", g[demucsDrums], want)
	}
	if g[demucsBass] != 0 {
		t.Fatalf("unity bass offset = %g, want 0", g[demucsBass])
	}
	if want := float32(math.Pow(10, DemucsMaxGain/20.0) - 1); math.Abs(float64(g[demucsOther]-want)) > 1e-6 {
		t.Fatalf("max gain other offset = %g, want %g", g[demucsOther], want)
	}
}

// Stem mute and individual gain edits take effect through non-spatial Dolby presets and when Dolby is bypassed.
func TestDolbyNonSpatialAndBypassApplyDemucsStemMix(t *testing.T) {
	const fade = 48000 * dolbyFadeMillis / 1000
	const total = 4 * fade
	vocals := [2]float32{0.25, -0.15}
	drums := [2]float32{0.15, 0.20}
	dry := make([]float32, total*2)
	payload := make([]float32, total*demucsFrameSamples)
	for i := range total {
		dry[2*i] = vocals[0] + drums[0]
		dry[2*i+1] = vocals[1] + drums[1]
		off := i * demucsFrameSamples
		payload[off] = demucsBedGain * dry[2*i]
		payload[off+1] = demucsBedGain * dry[2*i+1]
		payload[off+10] = demucsBedGain * vocals[0]
		payload[off+11] = demucsBedGain * vocals[1]
		payload[off+12] = demucsBedGain * drums[0]
		payload[off+13] = demucsBedGain * drums[1]
	}
	for _, tc := range []struct {
		name    string
		profile DolbyProfile
		gain    float32
	}{
		{"non-spatial Dolby preset", DolbyProfile{IntelligentEQ: 8}, 2},
		{"Dolby bypass", DolbyProfile{}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := &demucsStream{
				stream:  &dolbyTestStream{samples: dry},
				cancel:  func() {},
				results: make(chan demucsBlock, 2),
				wake:    make(chan struct{}, 1),
			}
			req := &demucsRequest{}
			source.request.Store(req)
			muted := demucsGains{demucsVocals: -1, demucsDrums: 0.5}
			source.wantedMix.Store(&muted)
			source.results <- demucsBlock{request: req, start: 0, bed: payload}
			s := &dolbyStream{
				stream: source,
				openEffect: func(_, channels int, _ DolbyProfile) (dolbyEffect, int) {
					if channels != 2 {
						t.Fatalf("expected 2-channel path, got %d", channels)
					}
					return &delayedEffect{delay: make([]float32, 4), gain: tc.gain}, 4
				},
			}
			profile := tc.profile
			s.requested.Store(&profile)
			defer s.Close()
			var got []float32
			var buf [512]float32
			for {
				n, err := s.Read(buf[:])
				got = append(got, buf[:n]...)
				if err == io.EOF {
					break
				}
				if err != nil || n == 0 {
					t.Fatalf("Read = %d, %v", n, err)
				}
			}
			if len(got) != len(dry) {
				t.Fatalf("got %d samples, want %d", len(got), len(dry))
			}
			// Past the initial fade-in and before the final fade-out, vocals are muted and drums are at 1.5x.
			mid := 2 * fade
			wantL := tc.gain * 1.5 * drums[0]
			wantR := tc.gain * 1.5 * drums[1]
			if math.Abs(float64(got[2*mid]-wantL)) > 1e-5 || math.Abs(float64(got[2*mid+1]-wantR)) > 1e-5 {
				t.Fatalf("mid frame = [%g %g], want [%g %g]", got[2*mid], got[2*mid+1], wantL, wantR)
			}
		})
	}
}

// Late blocks must fade to the original stereo, and a seek must discard the old bed.
func TestDemucsCrossfadesMissingBlocksAndDiscardsSeek(t *testing.T) {
	const fade = 48000 * dolbyFadeMillis / 1000
	dry := make([]float32, 12*fade)
	for i := 0; i < len(dry); i += 2 {
		dry[i], dry[i+1] = 0.2, -0.2
	}
	s := &demucsStream{stream: &dolbyTestStream{samples: dry}, results: make(chan demucsBlock, 2), wake: make(chan struct{}, 1)}
	req := &demucsRequest{}
	s.request.Store(req)
	payload := make([]float32, 4*fade*demucsFrameSamples)
	for i := 0; i < len(payload); i += demucsFrameSamples {
		payload[i], payload[i+1], payload[i+8] = 0.4, -0.4, 0.3
	}
	s.results <- demucsBlock{request: req, start: fade, bed: payload}
	stereo := make([]float32, len(dry))
	bed := make([]float32, len(dry)/2*atmosPCMChannels)
	weights := make([]float32, len(dry)/2)
	if n, err := s.readSurround(stereo, bed, weights); n != len(dry) || err != io.EOF {
		t.Fatalf("read = %d, %v", n, err)
	}
	for frame, want := range map[int]float32{0: 0, fade - 1: 0, 3 * fade: 0.3, 5*fade - 1: 0, 5 * fade: 0} {
		if got := bed[frame*atmosPCMChannels+8]; got != want {
			t.Errorf("height sample at %d = %g, want %g", frame, got, want)
		}
	}
	for i := atmosPCMChannels; i < len(bed); i += atmosPCMChannels {
		if step := bed[i+8] - bed[i+8-atmosPCMChannels]; step < -0.001 || step > 0.001 {
			t.Fatalf("height signal jumped by %g at frame %d", step, i/atmosPCMChannels)
		}
	}
	if err := s.SetPosition(0); err != nil {
		t.Fatal(err)
	}
	s.results <- demucsBlock{request: req, bed: payload}
	s.readSurround(stereo[:2*fade], bed[:fade*atmosPCMChannels], weights[:fade])
	for i := 0; i < fade*atmosPCMChannels; i += atmosPCMChannels {
		if bed[i] != 0.2 || bed[i+1] != -0.2 || bed[i+8] != 0 {
			t.Fatal("a model block from before the seek reached the new position")
		}
	}
}
