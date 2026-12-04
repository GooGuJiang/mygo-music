package app

import (
	"fmt"
	"math"
	"time"

	"github.com/egoist/mygo/ui"

	"mygo-music/internal/i18n"
	"mygo-music/internal/player"
)

// sectionDisplayLabel returns the localized section name based on settings
// ("en": Intro/Verse/Pre/Chorus/Post/Bridge/Inst/Outro; "zh": Chinese equivalents from i18n).
func (a *app) sectionDisplayLabel(kind int, fallback string) string {
	eng := player.SectionLabel(kind)
	if eng == "" {
		eng = fallback
	}
	if eng == "" {
		return ""
	}
	return i18n.TCIn(a.settings.SectionLabelLanguage, eng, "section")
}

// estimateSectionLabelWidth approximates the rendered pixel width of an ASCII or CJK section label.
func estimateSectionLabelWidth(label string) float32 {
	var w float32
	for _, r := range label {
		if r < 128 {
			w += 5.6
		} else {
			w += 10.0
		}
	}
	return w + 8
}

// sectionColor returns a distinct, readable color for each LinkSeg-9c functional section class.
func sectionColor(kind int, accent ui.Color) ui.Color {
	switch kind {
	case player.SectionIntro:
		return ui.Hex("#6ea8fe")
	case player.SectionVerse:
		return ui.Hex("#4ecdc4")
	case player.SectionPreChorus:
		return ui.Hex("#f7b267")
	case player.SectionChorus:
		if accent.A > 0 {
			return accent
		}
		return ui.Hex("#ff6b81")
	case player.SectionPostChorus:
		return ui.Hex("#d980fa")
	case player.SectionBridge:
		return ui.Hex("#9b87f5")
	case player.SectionInst:
		return ui.Hex("#63d471")
	case player.SectionOutro:
		return ui.Hex("#9aa5b1")
	default:
		return ui.Transparent
	}
}

// drawScrubberSections paints colored LinkSeg-9c section bands and crisp boundary dividers
// along the progress bar track while keeping played vs unplayed regions cleanly separated.
func drawScrubberSections(p *ui.Painter, r ui.Rect, y, thick, head float32, sections []player.TrackSection, dur float64, accent ui.Color, hot, smoking bool) {
	if len(sections) == 0 || dur <= 0 || r.W <= 0 {
		return
	}
	unplayedAlpha := float32(0.34)
	if hot {
		unplayedAlpha = 0.48
	}
	radius := thick / 2
	for _, sec := range sections {
		if sec.Kind == player.SectionSilence || sec.Label == "" {
			continue
		}
		col := sectionColor(sec.Kind, accent)
		if col.A == 0 {
			continue
		}
		x0 := r.X + r.W*float32(min(1, max(0, sec.Start.Seconds()/dur)))
		x1 := r.X + r.W*float32(min(1, max(0, sec.End.Seconds()/dur)))
		if x1-x0 < 1 {
			continue
		}
		atLeft := x0 <= r.X+0.5
		atRight := x1 >= r.X+r.W-0.5
		if smoking {
			segR := float32(0)
			if atLeft || atRight {
				segR = radius
			}
			p.Fill(ui.Rect{X: x0, Y: y, W: x1 - x0, H: thick}, col.Alpha(unplayedAlpha), segR)
		} else {
			// Paint played and unplayed halves separately so unplayed tint never washes out played fill.
			if head > x0 {
				playedEnd := min(head, x1)
				if playedEnd-x0 >= 0.5 {
					segR := float32(0)
					if atLeft && playedEnd >= x1-0.5 && atRight {
						segR = radius
					} else if atLeft {
						segR = radius
					}
					p.Fill(ui.Rect{X: x0, Y: y, W: playedEnd - x0, H: thick}, col.Alpha(0.95), segR)
				}
			}
			if x1 > head {
				unplayedStart := max(head, x0)
				if x1-unplayedStart >= 0.5 {
					segR := float32(0)
					if atRight {
						segR = radius
					}
					p.Fill(ui.Rect{X: unplayedStart, Y: y, W: x1 - unplayedStart, H: thick}, col.Alpha(unplayedAlpha), segR)
				}
			}
		}
		// Subtle boundary divider tick between sections.
		if x0 > r.X+2 && x0 < r.X+r.W-2 {
			p.Fill(ui.Rect{X: x0 - 0.75, Y: y - 1, W: 1.5, H: thick + 2}, ui.RGBA(0, 0, 0, 0.35), 0.5)
		}
	}
}

// drawBPMSectionBands tints the BPM curve background with LinkSeg-9c functional section colors.
func drawBPMSectionBands(p *ui.Painter, r ui.Rect, sections []player.TrackSection, duration float64, accent ui.Color) {
	if len(sections) == 0 || duration <= 0 || r.W <= 0 {
		return
	}
	for _, sec := range sections {
		if sec.Kind == player.SectionSilence || sec.Label == "" {
			continue
		}
		col := sectionColor(sec.Kind, accent)
		x0 := r.X + r.W*float32(min(1, max(0, sec.Start.Seconds()/duration)))
		x1 := r.X + r.W*float32(min(1, max(0, sec.End.Seconds()/duration)))
		if x1-x0 < 1 {
			continue
		}
		p.Fill(ui.Rect{X: x0, Y: r.Y, W: x1 - x0, H: r.H}, col.Alpha(0.11), 0)
		if x0 > r.X+1 && x0 < r.X+r.W-1 {
			p.Fill(ui.Rect{X: x0, Y: r.Y, W: 1, H: r.H}, col.Alpha(0.32), 0)
		}
	}
}

// scrubberPreviewOverlay displays a non-interactive floating tooltip above the progress bar
// while hovering or dragging, showing exact time, LinkSeg-9c section, and ChordNet chord.
func (a *app) scrubberPreviewOverlay(c *ui.Context, s ui.Element, st *scrubState, dur float64, hot bool) {
	if !hot || dur <= 0 {
		return
	}
	sections := a.pl.TrackSections()
	chords := a.pl.TrackChords()
	if len(sections) == 0 && len(chords) == 0 {
		return
	}
	var at time.Duration
	if st.active || st.held {
		at = secs(min(dur, max(0, st.v)))
	} else if st.hoverSeen {
		at = secs(min(1, max(0, st.hoverFrac)) * dur)
	} else {
		return
	}
	sec, hasSec := a.pl.TrackSectionAt(at)
	chord, hasChord := a.pl.TrackChordAt(at)
	pop := popoverColors(a.pal.dark)
	ui.Overlay(c, func() {
		pill := ui.Row(c.Key("scrub-preview")).AttachTo(s, ui.AnchorTop, ui.AnchorBottom).
			Margin(0, 0, 6, 0).Padding(4, 9).Gap(6).AlignItems(ui.Center).
			Radius(8).Background(pop.fill).Border(0.5, pop.edge).
			Shadow(0, 4, 14, -2, ui.RGBA(0, 0, 0, 0.22)).
			HitTest(func(float32, float32, ui.Rect) bool { return false })
		pill.Children(func() {
			ui.Text(c, clock(at)).FontSize(10.5).FontFeatures("tnum").FontWeight(600).TextColor(a.pal.text).Width(34).TextAlign(ui.Center)
			if len(sections) > 0 {
				label := "—"
				col := a.pal.faint
				if hasSec && sec.Label != "" {
					label = a.sectionDisplayLabel(sec.Kind, sec.Label)
					col = sectionColor(sec.Kind, a.pal.accent)
				}
				ui.Row(c).Width(52).Gap(4).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
					dotCol := col
					if !hasSec || sec.Label == "" {
						dotCol = ui.Transparent
					}
					ui.Box(c).Size(6, 6).Radius(3).Background(dotCol).Shrink(0)
					ui.Text(c, label).FontSize(10.5).FontWeight(700).TextColor(col).SingleLine()
				})
			}
			if len(chords) > 0 {
				name := "—"
				fg := a.pal.faint
				if hasChord && chord.Name != "" {
					name = chord.Name
					fg = a.pal.text
				}
				ui.Text(c, name).FontSize(10.5).FontWeight(700).FontFeatures("tnum").TextColor(fg).
					Width(52).TextAlign(ui.Center).Padding(1, 4).Radius(4).Background(a.pal.press).SingleLine()
			}
		})
	})
}

const (
	liveSectionBadgeWidth = 48
	liveChordBadgeWidth   = 52
	liveBadgeGap          = 4
)

// liveSectionChordPillWidth returns the exact fixed width of liveSectionChordPill
// for the current track, or 0 when neither sections nor chords are available.
func (a *app) liveSectionChordPillWidth() float32 {
	hasSections := len(a.pl.TrackSections()) > 0
	hasChords := len(a.pl.TrackChords()) > 0
	switch {
	case hasSections && hasChords:
		return liveSectionBadgeWidth + liveBadgeGap + liveChordBadgeWidth
	case hasSections:
		return liveSectionBadgeWidth
	case hasChords:
		return liveChordBadgeWidth
	default:
		return 0
	}
}

// liveSectionChordPill renders fixed-width real-time section and chord badges so
// changing from short labels ("C", "Pre") to long ones ("C#m7b5", "Chorus") never shifts layout.
func (a *app) liveSectionChordPill(c *ui.Context, at time.Duration, lightOnDark bool) {
	hasSections := len(a.pl.TrackSections()) > 0
	hasChords := len(a.pl.TrackChords()) > 0
	if !hasSections && !hasChords {
		return
	}
	sec, hasSec := a.pl.TrackSectionAt(at)
	chord, hasChord := a.pl.TrackChordAt(at)
	chordFg := a.pal.text
	chordMuted := a.pal.faint
	chordBg := a.pal.press
	if lightOnDark {
		chordFg = white.Alpha(0.92)
		chordMuted = white.Alpha(0.4)
		chordBg = white.Alpha(0.14)
	}
	ui.Row(c.Key("live-sec-chord")).Gap(liveBadgeGap).AlignItems(ui.Center).Shrink(0).Children(func() {
		if hasSections {
			label := "—"
			fg := chordMuted
			bg := chordBg
			if hasSec && sec.Label != "" {
				label = a.sectionDisplayLabel(sec.Kind, sec.Label)
				col := sectionColor(sec.Kind, a.pal.accent)
				fg = col
				bg = col.Alpha(0.16)
			}
			ui.Text(c, label).FontSize(9.5).FontWeight(700).TextColor(fg).
				Width(liveSectionBadgeWidth).TextAlign(ui.Center).Padding(1, 4).Radius(4).Background(bg).SingleLine()
		}
		if hasChords {
			name := "—"
			fg := chordMuted
			if hasChord && chord.Name != "" {
				name = chord.Name
				fg = chordFg
			}
			ui.Text(c, name).FontSize(10).FontWeight(700).FontFeatures("tnum").TextColor(fg).
				Width(liveChordBadgeWidth).TextAlign(ui.Center).Padding(1, 4).Radius(4).Background(chordBg).SingleLine()
		}
	})
}

// sectionBarLabels draws proportionally positioned, clickable section labels (Intro, Verse, Pre,
// Chorus, Post, Bridge, Inst, Outro) directly beneath a progress bar, skipping collisions cleanly.
func (a *app) sectionBarLabels(c *ui.Context, key string, bar *ui.Handle, dur float64, pos time.Duration, muted ui.Color, accent ui.Color) {
	sections := a.pl.TrackSections()
	if len(sections) == 0 || dur <= 0 {
		return
	}
	width := bar.Bounds(c).W
	if width < 80 {
		return
	}
	// Estimate label width (~5.6px/char + 6px padding) and prioritize keeping the active section visible.
	type placed struct {
		sec    player.TrackSection
		label  string
		x, w   float32
		active bool
	}
	var items []placed
	for _, sec := range sections {
		if sec.Kind == player.SectionSilence || sec.Label == "" {
			continue
		}
		label := a.sectionDisplayLabel(sec.Kind, sec.Label)
		x := width * float32(min(1, max(0, sec.Start.Seconds()/dur)))
		w := estimateSectionLabelWidth(label)
		if x+w > width {
			x = max(0, width-w)
		}
		active := pos >= sec.Start && pos < sec.End
		items = append(items, placed{sec: sec, label: label, x: x, w: w, active: active})
	}
	// Greedy non-overlapping placement; if an active section collides with the previous label, it replaces it.
	var visible []placed
	for _, it := range items {
		if len(visible) > 0 {
			prev := visible[len(visible)-1]
			if it.x < prev.x+prev.w+4 {
				if it.active && !prev.active {
					visible[len(visible)-1] = it
				}
				continue
			}
		}
		visible = append(visible, it)
	}
	if len(visible) == 0 {
		return
	}
	ui.Box(c.Key(key)).Height(14).Children(func() {
		for i, it := range visible {
			col := muted
			weight := 500
			if it.active {
				col = sectionColor(it.sec.Kind, accent)
				weight = 700
			}
			btn := ui.ButtonBase(c.Key(fmt.Sprintf("%s-%d", key, i))).
				Absolute().Left(float32(math.Round(float64(it.x)))).Top(0).Height(14).
				FocusRing(false).Cursor(ui.CursorPointer).Label(it.label)
			btn.Children(func() {
				ui.Text(c, it.label).FontSize(9.5).FontWeight(weight).TextColor(col).SingleLine()
			})
			if btn.Clicked() {
				a.pl.Seek(it.sec.Start)
				a.playbackMotion.position = it.sec.Start
				a.playbackMotion.last = c.Now()
				a.playbackMotion.valid = true
			}
		}
	})
}
