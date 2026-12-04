package app

import (
	"testing"
	"time"

	"github.com/egoist/mygo/audio"
	"github.com/egoist/mygo/ui"

	"mygo-music/internal/music"
	"mygo-music/internal/player"
)

// Dragging the progress bar seeks once, where it is let go: not as the
// pointer moves, even off the thin bar, and not to the end, which would
// play the next song, before it is let go.
func TestScrubSeeksOnRelease(t *testing.T) {
	a := newTestApp()
	a.pl.Cue([]music.Track{song("7", "宝船"), {ID: "8", Name: "下一首"}})
	a.pl.SetLyrics(nil)
	out := audio.NewPlayer(&silence{})
	out.SetVolume(0)
	out.Play()
	a.pl.Attach(out)
	defer out.Close()
	a.nowPlaying = true
	tt := ui.NewTester(a.view, 1200, 800)
	tt.Advance(time.Second)
	tt.Frame()
	bar, ok := tt.Find("Progress")
	if !ok {
		t.Fatal("no progress bar")
	}
	y := bar.Y + bar.H/2
	at := func(f float32) float32 { return bar.X + bar.W*f }

	tt.Press(at(0.25), y)
	tt.Frame()
	tt.Move(at(0.6), y-40) // off the bar, above it
	tt.Frame()
	tt.Move(at(1)+30, y+30) // past its end, below it
	tt.Frame()
	if pos := a.pl.Position(); pos > 10*time.Second {
		t.Fatalf("seeked to %v while dragging", pos)
	}
	if a.pl.Current().ID != "7" {
		t.Fatal("went to the next song while dragging")
	}
	tt.Move(at(0.6), y-40)
	tt.Frame()
	tt.Release(at(0.6), y-40)
	tt.Frame()
	tt.Frame()
	if pos := a.pl.Position(); pos < 110*time.Second || pos > 130*time.Second {
		t.Errorf("let go at 60%%, at %v", pos)
	}
}

// Clicking the BPM plot maps its local x coordinate to a clamped track seek.
func TestBPMSeekPosition(t *testing.T) {
	duration := 2 * time.Minute
	if got := bpmSeekPosition(75, 100, duration); got != 90*time.Second {
		t.Fatalf("middle BPM plot seek = %v", got)
	}
	if got := bpmSeekPosition(-10, 100, duration); got != 0 {
		t.Fatalf("left BPM plot seek = %v", got)
	}
	if got := bpmSeekPosition(120, 100, duration); got != duration {
		t.Fatalf("right BPM plot seek = %v", got)
	}
}

// Regression test: clicking the BPM plot previously panicked because its input
// handler called LayoutBounds() on a captured ui.Element after the build pass.
func TestBPMPlotClickSeeksWithoutPanic(t *testing.T) {
	a := newTestApp()
	a.pl.Cue([]music.Track{song("7", "宝船")})
	out := audio.NewPlayer(&silence{})
	out.SetVolume(0)
	out.Play()
	a.pl.Attach(out)
	defer out.Close()

	points := []player.BPMPoint{
		{At: 0, BPM: 118},
		{At: time.Minute, BPM: 124},
		{At: 2 * time.Minute, BPM: 120},
	}
	var plotRect ui.Rect
	tt := ui.NewTester(func(c *ui.Context) {
		ui.Box(c).Padding(12).Children(func() {
			a.bpmCurvePlot(c, points, nil, a.pl.Duration())
			plotRect = a.bpmPlot.Bounds(c)
		})
	}, 320, 160)
	tt.Frame()
	tt.Frame()
	if plotRect.W <= 0 || plotRect.H <= 0 {
		t.Fatalf("BPM plot was not laid out: %+v", plotRect)
	}
	tt.ClickAt(plotRect.X+plotRect.W*0.5, plotRect.Y+plotRect.H*0.5)
	tt.Frame()
	if pos := a.pl.Position(); pos < 90*time.Second || pos > 110*time.Second {
		t.Fatalf("clicking middle of BPM plot sought to %v, want ~100s", pos)
	}
}

// Regression test: previously the player bar pinned the live section/chord badge
// with Absolute().Right(44), causing the Repeat button to overlap the Intro pill.
func TestPlayerBarLiveBadgeDoesNotOverlapRepeat(t *testing.T) {
	a := newTestApp()
	const pillW = liveSectionBadgeWidth + liveBadgeGap + liveChordBadgeWidth
	for _, tc := range []struct {
		width    float32
		wantPill bool
	}{
		{440, true},
		{340, true},
		{260, false},
	} {
		var pillRect ui.Rect
		tt := ui.NewTester(func(c *ui.Context) {
			ui.Column(c).Width(tc.width).AlignItems(ui.Stretch).Children(func() {
				a.playerBarTransportRow(c, tc.width, pillW, func() {
					row := ui.Row(c.Key("live-sec-chord")).Gap(liveBadgeGap).Shrink(0)
					row.Children(func() {
						ui.Text(c, "Intro").Width(liveSectionBadgeWidth).SingleLine()
						ui.Text(c, "F#sus4").Width(liveChordBadgeWidth).SingleLine()
					})
					pillRect = row.LayoutBounds()
				})
			})
		}, 600, 120)
		tt.Frame()
		tt.Frame()
		rep, ok := tt.Find("Repeat")
		if !ok {
			t.Fatalf("width %.0f: missing Repeat button", tc.width)
		}
		if !tc.wantPill {
			if pillRect.W > 0 {
				t.Fatalf("width %.0f: expected pill hidden in narrow bar, got rect %+v", tc.width, pillRect)
			}
			continue
		}
		if pillRect.W <= 0 {
			t.Fatalf("width %.0f: expected pill laid out, got rect %+v", tc.width, pillRect)
		}
		if gap := pillRect.X - (rep.X + rep.W); gap < 7 {
			t.Fatalf("width %.0f: Repeat (%+v) overlaps or crowds live pill (%+v), gap=%.1f", tc.width, rep, pillRect, gap)
		}
		if pillRect.X+pillRect.W > tc.width+0.5 {
			t.Fatalf("width %.0f: live pill (%+v) overflows middle column", tc.width, pillRect)
		}
	}
}

// Switching Section Labels between English and Chinese in General settings updates
// sectionDisplayLabel for all 9-class section names immediately.
func TestSectionLabelLanguageSwitch(t *testing.T) {
	a := newTestApp()
	a.settingsPage = "general"
	if got := a.sectionDisplayLabel(player.SectionChorus, "Chorus"); got != "Chorus" {
		t.Fatalf("default chorus label = %q, want Chorus", got)
	}
	view := ui.NewTester(a.settingsView, 780, 720)
	view.Frame()
	if err := view.Click(T("Chinese")); err != nil {
		t.Fatalf("click Chinese: %v", err)
	}
	view.Frame()
	if a.settings.SectionLabelLanguage != "zh" {
		t.Fatalf("SectionLabelLanguage = %q, want zh", a.settings.SectionLabelLanguage)
	}
	if got := a.sectionDisplayLabel(player.SectionChorus, "Chorus"); got != "副歌" {
		t.Fatalf("zh chorus label = %q, want 副歌", got)
	}
	if got := a.sectionDisplayLabel(player.SectionPreChorus, "Pre"); got != "预副歌" {
		t.Fatalf("zh pre-chorus label = %q, want 预副歌", got)
	}
	if got := a.sectionDisplayLabel(player.SectionPostChorus, "Post"); got != "后副歌" {
		t.Fatalf("zh post-chorus label = %q, want 后副歌", got)
	}
	if err := view.Click(T("English")); err != nil {
		t.Fatalf("click English: %v", err)
	}
	view.Frame()
	if a.settings.SectionLabelLanguage != "en" {
		t.Fatalf("SectionLabelLanguage = %q, want en", a.settings.SectionLabelLanguage)
	}
	if got := a.sectionDisplayLabel(player.SectionChorus, "Chorus"); got != "Chorus" {
		t.Fatalf("en chorus label = %q, want Chorus", got)
	}
}
