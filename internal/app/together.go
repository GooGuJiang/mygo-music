package app

import (
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"mygo-music/internal/music"
	"mygo-music/internal/player"
)

var (
	togetherSyncInterval      = 1500 * time.Millisecond
	togetherHeartbeatInterval = 20 * time.Second
	togetherSuppressWindow    = 1200 * time.Millisecond
	togetherLocalHoldWindow   = 2500 * time.Millisecond
)

type togetherState struct {
	open        bool
	invite      string
	inviteInput ui.Handle
	busy        bool
	busyKind    string
	checking    bool
	err         string

	lib      *library
	room     *music.TogetherRoom
	gen      int
	stopLoop chan struct{}
	reportCh chan func() error
	applying bool

	localEditGen        int
	reportsPending      int
	localHoldUntil      time.Time
	wasLoading          bool
	clientSeq           int64
	lastServerSeq       int64
	lastClientSeq       int64
	lastCmdTimestamp    int64
	lastCmdKey          string
	lastVersion         string
	lastTrackIDs        []string
	reportedQueue       []string
	reportedMode        string
	reportedTrackID     string
	reportedPlaying     bool
	reportedPosMS       int64
	reportedAt          time.Time
	suppressReportUntil time.Time
	pendingSyncTrack    string
	pendingSyncPlaying  bool
	pendingSyncPos      time.Duration
	pendingSyncAt       time.Time
	pendingNoticeSync   bool
	syncTicks           int
	syncInFlight        bool
	heartbeatInFlight   bool
	hadPartner          bool
}

// togetherLib returns the active Listen Together room's library, or the
// currently selected source if it supports Listen Together.
func (a *app) togetherLib() *library {
	if a.together.lib != nil {
		return a.together.lib
	}
	if a.library != nil && supportsTogether(a.library) {
		return a.library
	}
	return nil
}

func supportsTogether(lib *library) bool {
	if lib == nil {
		return false
	}
	if _, ok := lib.src.(music.Together); !ok {
		return false
	}
	return lib.can("togetherJoin") || lib.can("togetherCreate")
}

// canTogether reports whether the currently selected source supports Listen Together.
func (a *app) canTogether() bool {
	return a.library != nil && supportsTogether(a.library)
}

func (a *app) togetherActive() bool {
	return a.together.room != nil && a.together.room.RoomID != ""
}

func (a *app) isTogetherOwner() bool {
	r := a.together.room
	if r == nil {
		return false
	}
	if r.Status == "togetherOwner" || r.Status == "waiting" {
		return true
	}
	if a.together.lib != nil && a.together.lib.account != nil && r.CreatorID != "" {
		return r.CreatorID == a.together.lib.account.ID
	}
	return false
}

// disableAutomixForTogether turns Automix off and cancels any queued crossfade
// when Listen Together begins.
func (a *app) disableAutomixForTogether() {
	if a.pl != nil {
		a.pl.CancelAutomix()
	}
	if a.settings.Automix {
		a.settings.Automix = false
		a.settings.save()
	}
}

// restoreTogetherRoom checks whether the signed-in account is still in an active
// Listen Together room after an app restart (or from another device) and rejoins it.
func (a *app) restoreTogetherRoom(lib *library) {
	if lib == nil || lib.togetherRestored || lib.account == nil || !lib.can("togetherStatus") || a.togetherActive() {
		return
	}
	src, ok := lib.src.(music.Together)
	if !ok {
		return
	}
	lib.togetherRestored = true
	gen := a.together.gen
	go func() {
		room, err := src.TogetherStatus()
		a.post(func() {
			if a.together.gen != gen || a.togetherActive() || err != nil {
				return
			}
			if room == nil || room.RoomID == "" || room.Status == "alone" {
				if a.settings.TogetherSource == lib.id && a.settings.TogetherRoom != "" {
					a.settings.TogetherSource = ""
					a.settings.TogetherRoom = ""
					a.settings.save()
				}
				return
			}
			remembered := a.settings.TogetherSource == lib.id && a.settings.TogetherRoom == room.RoomID
			if len(room.Members) < 2 && !remembered {
				return
			}
			a.enterTogetherRoom(lib, room, false)
			a.together.pendingNoticeSync = len(room.Members) >= 2
			a.applyTogetherRoom(room, true)
			a.toast = T("Restored Listen Together")
		})
	}()
}

func (a *app) openTogetherDialog() {
	a.together.open = true
	a.together.err = ""
	if a.togetherActive() {
		// Refresh room state gently without forcing a seek/reload of current playback.
		a.pollTogetherSync(a.together.gen, false, false)
		return
	}
	lib := a.togetherLib()
	if lib == nil || lib.signedOut() || !lib.can("togetherStatus") || a.together.busy || a.together.checking {
		return
	}
	src, ok := lib.src.(music.Together)
	if !ok {
		return
	}
	gen := a.together.gen
	a.together.checking = true
	go func() {
		room, err := src.TogetherStatus()
		a.post(func() {
			a.together.checking = false
			if a.together.gen != gen || a.togetherActive() || err != nil || room == nil || room.RoomID == "" || room.Status == "alone" {
				return
			}
			a.enterTogetherRoom(lib, room, false)
			a.applyTogetherRoom(room, true)
		})
	}()
}

func (a *app) createTogetherRoom() {
	lib := a.togetherLib()
	if lib == nil || a.together.busy {
		return
	}
	if lib.signedOut() {
		a.promptSignIn(lib)
		return
	}
	src, ok := lib.src.(music.Together)
	if !ok || !lib.can("togetherCreate") {
		a.together.err = T("This source doesn't support creating a Listen Together room")
		return
	}
	var songID string
	if tr := a.pl.Current(); tr != nil && tr.Source == lib.id && tr.ShowID == "" {
		songID = tr.ID
	}
	a.together.busy, a.together.busyKind, a.together.err = true, "create", ""
	gen := a.together.gen
	go func() {
		room, err := src.TogetherCreate(songID)
		a.post(func() {
			if a.together.busyKind == "create" {
				a.together.busy, a.together.busyKind = false, ""
			}
			if a.together.gen != gen {
				return
			}
			if err != nil {
				if errors.Is(err, music.ErrSignIn) {
					a.promptSignIn(lib)
				}
				a.together.err = err.Error()
				return
			}
			if room == nil || room.RoomID == "" {
				a.together.err = T("Couldn't create a Listen Together room")
				return
			}
			a.enterTogetherRoom(lib, room, true)
			a.pushTogetherState(true)
			a.toast = T("Listen Together room created")
		})
	}()
}

func (a *app) joinTogetherRoom() {
	lib := a.togetherLib()
	if lib == nil || a.together.busy {
		return
	}
	invite := strings.TrimSpace(a.together.invite)
	if invite == "" {
		return
	}
	if lib.signedOut() {
		a.promptSignIn(lib)
		return
	}
	src, ok := lib.src.(music.Together)
	if !ok || !lib.can("togetherJoin") {
		a.together.err = T("This source doesn't support joining a Listen Together room")
		return
	}
	a.together.busy, a.together.busyKind, a.together.err = true, "join", ""
	gen := a.together.gen
	go func() {
		room, err := src.TogetherJoin(invite)
		a.post(func() {
			if a.together.busyKind == "join" {
				a.together.busy, a.together.busyKind = false, ""
			}
			if a.together.gen != gen {
				return
			}
			if err != nil {
				if errors.Is(err, music.ErrSignIn) {
					a.promptSignIn(lib)
				}
				a.together.err = err.Error()
				return
			}
			if room == nil || room.RoomID == "" {
				a.together.err = T("Couldn't join the Listen Together room")
				return
			}
			a.together.invite = ""
			a.enterTogetherRoom(lib, room, false)
			a.together.pendingNoticeSync = true
			a.applyTogetherRoom(room, true)
			a.toast = T("Joined Listen Together")
		})
	}()
}

func (a *app) leaveTogetherRoom() {
	if !a.togetherActive() || a.together.busy {
		return
	}
	lib := a.together.lib
	roomID := a.together.room.RoomID
	owner := a.isTogetherOwner()
	src, ok := lib.src.(music.Together)
	a.clearTogetherRoom("")
	if !ok || !lib.can("togetherLeave") {
		return
	}
	go func() {
		err := src.TogetherLeave(roomID)
		a.post(func() {
			if err != nil {
				a.actionFailed(lib, err, T("Couldn't leave Listen Together"))
				return
			}
			if owner {
				a.toast = T("Disbanded Listen Together room")
			} else {
				a.toast = T("Left Listen Together room")
			}
		})
	}()
}

func (a *app) enterTogetherRoom(lib *library, room *music.TogetherRoom, created bool) {
	a.stopTogetherLoop()
	a.disableAutomixForTogether()

	t := &a.together
	t.gen++
	t.lib = lib
	t.room = cloneTogetherRoom(room)
	t.err = ""
	t.localEditGen = 0
	t.reportsPending = 0
	t.localHoldUntil = time.Time{}
	t.wasLoading = a.pl != nil && a.pl.Loading()
	t.clientSeq = 0
	t.lastServerSeq = 0
	t.lastClientSeq = 0
	t.lastCmdTimestamp = 0
	t.lastCmdKey = ""
	t.lastVersion = room.Version
	t.lastTrackIDs = slices.Clone(room.TrackIDs)
	t.suppressReportUntil = time.Time{}
	t.pendingSyncTrack = ""
	t.pendingSyncPlaying = false
	t.pendingSyncPos = 0
	t.pendingSyncAt = time.Time{}
	t.pendingNoticeSync = false
	t.syncTicks = 0
	t.syncInFlight = false
	t.heartbeatInFlight = false
	t.hadPartner = len(room.Members) >= 2
	if created {
		t.reportedQueue = nil
		t.reportedMode = ""
		t.reportedTrackID = ""
		t.reportedPlaying = false
		t.reportedPosMS = 0
		t.reportedAt = time.Time{}
	} else {
		a.snapshotTogetherLocal()
	}
	if a.settings.TogetherSource != lib.id || a.settings.TogetherRoom != room.RoomID {
		a.settings.TogetherSource = lib.id
		a.settings.TogetherRoom = room.RoomID
		a.settings.save()
	}
	a.startTogetherLoop(t.gen)
}

func (a *app) clearTogetherRoom(toast string) {
	a.stopTogetherLoop()
	if a.settings.TogetherSource != "" || a.settings.TogetherRoom != "" {
		a.settings.TogetherSource = ""
		a.settings.TogetherRoom = ""
		a.settings.save()
	}
	t := &a.together
	t.gen++
	t.lib = nil
	t.room = nil
	t.busy = false
	t.busyKind = ""
	t.applying = false
	t.localEditGen = 0
	t.reportsPending = 0
	t.localHoldUntil = time.Time{}
	t.wasLoading = false
	t.syncInFlight = false
	t.heartbeatInFlight = false
	t.hadPartner = false
	t.lastServerSeq = 0
	t.lastClientSeq = 0
	t.lastCmdTimestamp = 0
	t.lastCmdKey = ""
	t.lastVersion = ""
	t.lastTrackIDs = nil
	t.reportedQueue = nil
	t.reportedMode = ""
	t.reportedTrackID = ""
	t.reportedPlaying = false
	t.reportedPosMS = 0
	t.reportedAt = time.Time{}
	t.suppressReportUntil = time.Time{}
	t.pendingSyncTrack = ""
	t.pendingSyncPlaying = false
	t.pendingSyncPos = 0
	t.pendingSyncAt = time.Time{}
	t.pendingNoticeSync = false
	t.syncTicks = 0
	if toast != "" {
		a.toast = toast
	}
}

func (a *app) stopTogetherLoop() {
	if a.together.stopLoop != nil {
		close(a.together.stopLoop)
		a.together.stopLoop = nil
	}
	a.together.reportCh = nil
}

func (a *app) startTogetherLoop(gen int) {
	stop := make(chan struct{})
	reports := make(chan func() error, 32)
	a.together.stopLoop = stop
	a.together.reportCh = reports

	// Serialized outgoing report worker: ensures playlist updates always reach
	// NetEase before subsequent play commands, matching official cmdFilter rules.
	go func() {
		for {
			select {
			case <-stop:
				return
			case fn := <-reports:
				err := fn()
				a.post(func() {
					if a.together.gen != gen {
						return
					}
					if a.together.reportsPending > 0 {
						a.together.reportsPending--
					}
					if errors.Is(err, music.ErrUnavailable) {
						a.clearTogetherRoom(T("Listen Together ended"))
					}
				})
			}
		}
	}()

	if togetherSyncInterval <= 0 {
		return
	}
	syncEvery := togetherSyncInterval
	hbEvery := togetherHeartbeatInterval
	if hbEvery <= 0 {
		hbEvery = 20 * time.Second
	}
	go func() {
		syncTicker := time.NewTicker(syncEvery)
		hbTicker := time.NewTicker(hbEvery)
		defer syncTicker.Stop()
		defer hbTicker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-syncTicker.C:
				a.post(func() {
					if a.together.gen != gen || !a.togetherActive() {
						return
					}
					a.together.syncTicks++
					notice := a.together.pendingNoticeSync
					a.together.pendingNoticeSync = false
					// Periodically ask the partner for a fresh progress report
					// while playing so long songs stay tightly aligned.
					if !notice && a.together.syncTicks%10 == 0 && a.pl.Playing() && len(a.together.room.Members) >= 2 {
						notice = true
					}
					a.pollTogetherSync(gen, false, notice)
				})
			case <-hbTicker.C:
				a.post(func() { a.sendTogetherHeartbeat(gen) })
			}
		}
	}()
}

func (a *app) enqueueTogetherReport(fn func() error) {
	t := &a.together
	t.localEditGen++
	t.reportsPending++
	t.localHoldUntil = time.Now().Add(togetherLocalHoldWindow)
	gen := t.gen
	ch := t.reportCh
	if ch == nil {
		go func() {
			err := fn()
			a.post(func() {
				if a.together.gen != gen {
					return
				}
				if a.together.reportsPending > 0 {
					a.together.reportsPending--
				}
				if errors.Is(err, music.ErrUnavailable) {
					a.clearTogetherRoom(T("Listen Together ended"))
				}
			})
		}()
		return
	}
	select {
	case ch <- fn:
	default:
		t.reportsPending--
	}
}

func (a *app) syncTogetherNow() {
	if !a.togetherActive() {
		return
	}
	a.pollTogetherSync(a.together.gen, true, true)
}

func (a *app) pollTogetherSync(gen int, manual, notice bool) {
	t := &a.together
	if t.gen != gen || !a.togetherActive() || t.syncInFlight {
		return
	}
	// Do not pull stale state while local track/seek/queue changes are still
	// propagating to NetEase, or the player will snap back.
	if !manual && (t.reportsPending > 0 || time.Now().Before(t.localHoldUntil)) {
		return
	}
	lib := t.lib
	src, ok := lib.src.(music.Together)
	if !ok || !lib.can("togetherSync") {
		return
	}
	roomID := t.room.RoomID
	known := slices.Clone(t.lastTrackIDs)
	editGen := t.localEditGen
	t.syncInFlight = true
	if manual {
		t.busy, t.busyKind = true, "sync"
	}
	go func() {
		room, err := src.TogetherSync(roomID, known, notice)
		a.post(func() {
			if a.together.gen != gen {
				return
			}
			a.together.syncInFlight = false
			if manual && a.together.busyKind == "sync" {
				a.together.busy, a.together.busyKind = false, ""
			}
			if err != nil {
				if errors.Is(err, music.ErrUnavailable) {
					a.clearTogetherRoom(T("Listen Together ended"))
					return
				}
				if manual {
					a.together.err = err.Error()
				}
				return
			}
			if !manual && (a.together.localEditGen != editGen || a.together.reportsPending > 0 || time.Now().Before(a.together.localHoldUntil)) {
				// A local action occurred while this poll was in flight: still
				// honor room closure and member updates, but never snap playback back.
				a.applyTogetherMetadataOnly(room)
				return
			}
			a.applyTogetherRoom(room, manual)
		})
	}()
}

func (a *app) applyTogetherMetadataOnly(room *music.TogetherRoom) {
	if room == nil || room.RoomID == "" || room.Status == "alone" {
		a.clearTogetherRoom(T("Listen Together ended"))
		return
	}
	t := &a.together
	if t.room == nil {
		return
	}
	t.room.Members = slices.Clone(room.Members)
	t.room.Status = room.Status
	if !t.hadPartner && len(room.Members) >= 2 {
		t.hadPartner = true
		if partner := a.togetherPartnerName(); partner != "" {
			a.toast = Tf("%s joined Listen Together", partner)
		}
		if a.isTogetherOwner() {
			a.pushTogetherState(len(room.TrackIDs) == 0)
		}
	}
}

func (a *app) sendTogetherHeartbeat(gen int) {
	t := &a.together
	if t.gen != gen || !a.togetherActive() || t.heartbeatInFlight {
		return
	}
	lib := t.lib
	src, ok := lib.src.(music.Together)
	if !ok || !lib.can("togetherHeartbeat") {
		return
	}
	tr := a.pl.Current()
	if tr == nil || tr.Source != lib.id || tr.ShowID != "" {
		return
	}
	roomID := t.room.RoomID
	songID := tr.ID
	status := togetherPlayStatus(a.pl.Playing())
	progress := max(int64(1), a.pl.Position().Milliseconds())
	t.heartbeatInFlight = true
	go func() {
		err := src.TogetherHeartbeat(roomID, songID, status, progress)
		a.post(func() {
			if a.together.gen != gen {
				return
			}
			a.together.heartbeatInFlight = false
			if errors.Is(err, music.ErrUnavailable) {
				a.clearTogetherRoom(T("Listen Together ended"))
			}
		})
	}()
}

func (a *app) pushTogetherState(includeList bool) {
	if !a.togetherActive() {
		return
	}
	t := &a.together
	lib := t.lib
	src, ok := lib.src.(music.Together)
	if !ok {
		return
	}
	ids := a.togetherQueueIDs(lib.id)
	mode := a.togetherPlayMode()
	roomID := t.room.RoomID

	if includeList && len(ids) > 0 && lib.can("togetherReportList") {
		t.reportedQueue = slices.Clone(ids)
		t.reportedMode = mode
		t.lastTrackIDs = slices.Clone(ids)
		req := music.TogetherListReport{
			RoomID:   roomID,
			Type:     "REPLACE",
			PlayMode: mode,
			TrackIDs: slices.Clone(ids),
		}
		a.enqueueTogetherReport(func() error { return src.TogetherReportList(req) })
	}

	if tr := a.pl.Current(); tr != nil && tr.Source == lib.id && tr.ShowID == "" && lib.can("togetherReportCommand") {
		t.clientSeq++
		posMS := max(int64(0), a.pl.Position().Milliseconds())
		playing := a.pl.Playing()
		t.reportedTrackID = tr.ID
		t.reportedPlaying = playing
		t.reportedPosMS = posMS
		t.reportedAt = time.Now()
		cmd := music.TogetherCommandReport{
			RoomID:       roomID,
			Type:         "PROGRESS",
			PlayStatus:   togetherPlayStatus(playing),
			Progress:     posMS,
			FormerSongID: tr.ID,
			TargetSongID: tr.ID,
			ClientSeq:    t.clientSeq,
		}
		a.enqueueTogetherReport(func() error { return src.TogetherReportCommand(cmd) })
	}
}

func (a *app) applyTogetherRoom(room *music.TogetherRoom, force bool) {
	if room == nil || room.RoomID == "" || room.Status == "alone" {
		a.clearTogetherRoom(T("Listen Together ended"))
		return
	}
	t := &a.together
	prevShareURL, prevShareText := "", ""
	if t.room != nil {
		prevShareURL, prevShareText = t.room.ShareURL, t.room.ShareText
	}
	updated := cloneTogetherRoom(room)
	if updated.ShareURL == "" {
		updated.ShareURL = prevShareURL
	}
	if updated.ShareText == "" {
		updated.ShareText = prevShareText
	}
	t.room = updated

	// When a friend joins our waiting room, always push our current live
	// playback progress (and queue if empty on the server) so they sync right away.
	if !t.hadPartner && len(updated.Members) >= 2 {
		t.hadPartner = true
		if !force {
			if partner := a.togetherPartnerName(); partner != "" {
				a.toast = Tf("%s joined Listen Together", partner)
			}
			if a.isTogetherOwner() {
				a.pushTogetherState(len(updated.TrackIDs) == 0)
			}
		}
	}

	t.applying = true
	defer func() {
		t.applying = false
		a.snapshotTogetherLocal()
	}()

	// Sync play mode.
	if updated.PlayMode != "" && (force || updated.PlayMode != t.reportedMode) {
		shuffle, repeat := parseTogetherPlayMode(updated.PlayMode)
		a.pl.SetPlayMode(shuffle, repeat)
	}

	cmd := updated.Command
	cmdIsNew := a.shouldApplyTogetherCommand(cmd, force)

	// Sync playlist when tracks changed and plugin resolved them.
	listChanged := len(updated.Tracks) > 0 && (force || updated.Version != t.lastVersion || !slices.Equal(updated.TrackIDs, t.lastTrackIDs))
	if listChanged {
		cur := a.pl.Current()
		targetID := ""
		if cmd != nil && cmd.TargetSongID != "" {
			targetID = cmd.TargetSongID
		} else if cur != nil {
			targetID = cur.ID
		}
		// If the same track is already playing and there is no fresh partner command,
		// update the queue in place so playback never restarts from 0:00.
		if !cmdIsNew && cur != nil && targetID == cur.ID && a.pl.ReplaceQueueKeepCurrent(updated.Tracks) {
			t.lastVersion = updated.Version
			t.lastTrackIDs = slices.Clone(updated.TrackIDs)
			t.suppressReportUntil = time.Now().Add(togetherSuppressWindow)
			return
		}
		start := 0
		if targetID != "" {
			if idx := slices.IndexFunc(updated.Tracks, func(tr music.Track) bool { return tr.ID == targetID }); idx >= 0 {
				start = idx
			}
		}
		playing := false
		var pos time.Duration
		if cmd != nil {
			playing = cmd.PlayStatus == "PLAY"
			pos = togetherTargetPosition(cmd, updated.ServerTime, updated.Tracks[start].Length())
			a.markCommandApplied(cmd)
		} else if cur != nil {
			playing = a.pl.Playing()
			pos = a.pl.Position()
		}
		a.recordPendingRemoteSync(updated.Tracks[start].ID, playing, pos)
		a.pl.SyncQueue(updated.Tracks, start, playing, pos)
		t.lastVersion = updated.Version
		t.lastTrackIDs = slices.Clone(updated.TrackIDs)
		return
	}
	if len(updated.TrackIDs) > 0 {
		t.lastTrackIDs = slices.Clone(updated.TrackIDs)
	}
	if updated.Version != "" {
		t.lastVersion = updated.Version
	}

	if cmd == nil {
		return
	}
	cur := a.pl.Current()
	var trackDur time.Duration
	if cur != nil {
		trackDur = cur.Length()
	}
	pos := togetherTargetPosition(cmd, updated.ServerTime, trackDur)
	playing := cmd.PlayStatus == "PLAY"

	// Even if serverSeq hasn't changed, correct noticeable drift when we have a
	// server timestamp on a partner's playing command.
	if !cmdIsNew {
		if cmd.PlayStatus == "PLAY" && cmd.Timestamp > 0 && cur != nil && cur.ID == cmd.TargetSongID && !a.pl.Loading() {
			if !a.isSelfCommand(cmd) && absDuration(a.pl.Position()-pos) > 2500*time.Millisecond {
				t.suppressReportUntil = time.Now().Add(togetherSuppressWindow)
				a.pl.Seek(pos)
			}
		}
		return
	}

	a.markCommandApplied(cmd)
	if cmd.TargetSongID != "" && (cur == nil || cur.ID != cmd.TargetSongID) {
		q := a.pl.Queue()
		if idx := slices.IndexFunc(q, func(tr music.Track) bool { return tr.ID == cmd.TargetSongID }); idx >= 0 {
			pos = togetherTargetPosition(cmd, updated.ServerTime, q[idx].Length())
			a.recordPendingRemoteSync(q[idx].ID, playing, pos)
			a.pl.JumpAt(idx, playing, pos)
			return
		}
		if len(updated.Tracks) > 0 {
			if idx := slices.IndexFunc(updated.Tracks, func(tr music.Track) bool { return tr.ID == cmd.TargetSongID }); idx >= 0 {
				pos = togetherTargetPosition(cmd, updated.ServerTime, updated.Tracks[idx].Length())
				a.recordPendingRemoteSync(updated.Tracks[idx].ID, playing, pos)
				a.pl.SyncQueue(updated.Tracks, idx, playing, pos)
				return
			}
		}
		return
	}
	t.suppressReportUntil = time.Now().Add(togetherSuppressWindow)
	if a.pl.Loading() && cur != nil && cur.ID == cmd.TargetSongID {
		a.recordPendingRemoteSync(cur.ID, playing, pos)
	}
	a.pl.SetPlaying(playing)
	seekThreshold := 1500 * time.Millisecond
	if force {
		seekThreshold = 300 * time.Millisecond
	}
	if cur != nil && absDuration(a.pl.Position()-pos) > seekThreshold {
		a.pl.Seek(pos)
	}
}

func (a *app) recordPendingRemoteSync(trackID string, playing bool, pos time.Duration) {
	now := time.Now()
	t := &a.together
	t.pendingSyncTrack = trackID
	t.pendingSyncPlaying = playing
	t.pendingSyncPos = pos
	t.pendingSyncAt = now
	t.suppressReportUntil = now.Add(togetherSuppressWindow)
}

func (a *app) isSelfCommand(cmd *music.TogetherCommand) bool {
	if cmd == nil {
		return false
	}
	t := &a.together
	if cmd.UserID != "" && t.lib != nil && t.lib.account != nil && cmd.UserID == t.lib.account.ID {
		return true
	}
	if cmd.ClientSeq > 0 && cmd.ClientSeq == t.clientSeq && cmd.TargetSongID != "" && cmd.TargetSongID == t.reportedTrackID {
		return true
	}
	return false
}

func (a *app) shouldApplyTogetherCommand(cmd *music.TogetherCommand, force bool) bool {
	if cmd == nil {
		return false
	}
	t := &a.together
	cur := a.pl.Current()
	// Never overwrite our live playback with our own older command or when alone
	// in a waiting room, unless nothing is loaded locally yet (e.g. cold restore).
	if cur != nil && a.isSelfCommand(cmd) {
		a.markCommandApplied(cmd)
		return false
	}
	if cur != nil && t.room != nil && len(t.room.Members) < 2 && t.room.Status == "waiting" {
		a.markCommandApplied(cmd)
		return false
	}
	if force {
		// On manual Sync Now with the same track already playing, only re-seek if
		// the command is genuinely newer or carries a server timestamp for drift math;
		// never jump back to a stale 0:00 command already applied earlier.
		if cur != nil && cur.ID == cmd.TargetSongID && cmd.Timestamp == 0 {
			if cmd.ServerSeq > 0 && cmd.ServerSeq <= t.lastServerSeq && cmd.ClientSeq <= t.lastClientSeq && togetherCmdKey(cmd) == t.lastCmdKey {
				return false
			}
			if cmd.ServerSeq == 0 && togetherCmdKey(cmd) == t.lastCmdKey {
				return false
			}
		}
		return true
	}
	if cmd.ServerSeq > 0 {
		if cmd.ServerSeq > t.lastServerSeq {
			return true
		}
		if cmd.ServerSeq < t.lastServerSeq {
			return false
		}
		// Equal serverSeq: still accept if clientSeq or timestamp advanced, or key differs.
		if cmd.ClientSeq > t.lastClientSeq || cmd.Timestamp > t.lastCmdTimestamp {
			return true
		}
		return togetherCmdKey(cmd) != t.lastCmdKey
	}
	return togetherCmdKey(cmd) != t.lastCmdKey
}

func (a *app) markCommandApplied(cmd *music.TogetherCommand) {
	if cmd == nil {
		return
	}
	t := &a.together
	if cmd.ServerSeq > t.lastServerSeq {
		t.lastServerSeq = cmd.ServerSeq
		t.lastClientSeq = cmd.ClientSeq
	} else if cmd.ServerSeq == t.lastServerSeq && cmd.ClientSeq > t.lastClientSeq {
		t.lastClientSeq = cmd.ClientSeq
	}
	if cmd.Timestamp > t.lastCmdTimestamp {
		t.lastCmdTimestamp = cmd.Timestamp
	}
	t.lastCmdKey = togetherCmdKey(cmd)
}

func togetherCmdKey(cmd *music.TogetherCommand) string {
	return cmd.Type + "|" + cmd.PlayStatus + "|" + cmd.TargetSongID + "|" + cmd.UserID + "|" +
		time.Duration(cmd.Progress).String() + "|" + time.Duration(cmd.ServerSeq).String() + "|" +
		time.Duration(cmd.ClientSeq).String() + "|" + time.Duration(cmd.Timestamp).String()
}

func togetherTargetPosition(cmd *music.TogetherCommand, serverTime int64, trackDur time.Duration) time.Duration {
	if cmd == nil {
		return 0
	}
	ms := max(int64(0), cmd.Progress)
	if cmd.PlayStatus == "PLAY" && cmd.Timestamp > 0 && serverTime > cmd.Timestamp {
		drift := serverTime - cmd.Timestamp
		maxDrift := int64(600_000)
		if trackDur > 0 {
			maxDrift = trackDur.Milliseconds()
		}
		if drift > 0 && drift <= maxDrift {
			ms += drift
		}
	}
	if trackDur > time.Second {
		limit := trackDur.Milliseconds() - 1000
		if ms > limit {
			ms = limit
		}
	}
	return time.Duration(ms) * time.Millisecond
}

func (a *app) snapshotTogetherLocal() {
	t := &a.together
	if t.lib == nil || a.pl == nil {
		return
	}
	t.reportedQueue = a.togetherQueueIDs(t.lib.id)
	t.reportedMode = a.togetherPlayMode()
	if tr := a.pl.Current(); tr != nil && tr.Source == t.lib.id && tr.ShowID == "" {
		t.reportedTrackID = tr.ID
		t.reportedPlaying = a.pl.Playing()
		t.reportedPosMS = max(int64(0), a.pl.Position().Milliseconds())
		t.reportedAt = time.Now()
	} else {
		t.reportedTrackID = ""
		t.reportedPlaying = false
		t.reportedPosMS = 0
		t.reportedAt = time.Time{}
	}
}

// onTogetherPlayerChanged pushes local playback and queue changes to the room,
// while compensating buffering time after remote track loads without echoing back.
func (a *app) onTogetherPlayerChanged() {
	t := &a.together
	if !a.togetherActive() || t.applying {
		return
	}
	lib := t.lib
	src, ok := lib.src.(music.Together)
	if !ok {
		return
	}

	tr := a.pl.Current()
	// Handle completion of a remotely triggered track load: compensate for audio
	// buffering latency and refresh our local snapshot without echoing PROGRESS.
	if t.pendingSyncTrack != "" {
		if tr != nil && tr.ID == t.pendingSyncTrack {
			if a.pl.Loading() {
				return
			}
			pendingPos := t.pendingSyncPos
			pendingPlaying := t.pendingSyncPlaying
			pendingAt := t.pendingSyncAt
			t.pendingSyncTrack = ""
			if pendingPlaying && a.pl.Playing() {
				target := pendingPos + time.Since(pendingAt)
				if dur := tr.Length(); dur > time.Second && target > dur-time.Second {
					target = dur - time.Second
				}
				if absDuration(a.pl.Position()-target) > 400*time.Millisecond {
					t.applying = true
					t.suppressReportUntil = time.Now().Add(togetherSuppressWindow)
					a.pl.Seek(target)
					t.applying = false
				}
			}
			a.snapshotTogetherLocal()
			return
		}
		// Listener manually switched to another track while the remote one was loading.
		t.pendingSyncTrack = ""
	}

	roomID := t.room.RoomID
	ids := a.togetherQueueIDs(lib.id)
	mode := a.togetherPlayMode()
	queueChanged := len(ids) > 0 && !slices.Equal(ids, t.reportedQueue)
	modeChanged := mode != t.reportedMode
	if (queueChanged || modeChanged) && lib.can("togetherReportList") {
		listType := "REPLACE"
		if !queueChanged && modeChanged {
			listType = "PLAYMODE_CHANGE"
		}
		t.reportedQueue = slices.Clone(ids)
		t.reportedMode = mode
		if len(ids) > 0 {
			t.lastTrackIDs = slices.Clone(ids)
		}
		req := music.TogetherListReport{
			RoomID:   roomID,
			Type:     listType,
			PlayMode: mode,
			TrackIDs: slices.Clone(ids),
		}
		a.enqueueTogetherReport(func() error { return src.TogetherReportList(req) })
	}

	if tr == nil || tr.Source != lib.id || tr.ShowID != "" || !lib.can("togetherReportCommand") {
		return
	}
	now := time.Now()
	loading := a.pl.Loading()
	wasLoading := t.wasLoading
	t.wasLoading = loading
	playing := a.pl.Playing()
	posMS := max(int64(0), a.pl.Position().Milliseconds())

	var cmdType string
	switch {
	case tr.ID != t.reportedTrackID:
		cmdType = "GOTO"
	case playing != t.reportedPlaying:
		if playing {
			cmdType = "PLAY"
		} else {
			cmdType = "PAUSE"
		}
	default:
		if wasLoading && !loading {
			// Local track finished buffering: refresh the clock anchor instead of
			// treating load latency as a manual seek back to 0.
			t.reportedPosMS = posMS
			t.reportedAt = now
			return
		}
		if now.Before(t.suppressReportUntil) || loading {
			return
		}
		expected := t.reportedPosMS
		if t.reportedPlaying && !t.reportedAt.IsZero() {
			expected += now.Sub(t.reportedAt).Milliseconds()
		}
		diff := posMS - expected
		if diff < 0 {
			diff = -diff
		}
		if diff > 1500 {
			cmdType = "PROGRESS"
		}
	}
	if cmdType == "" {
		return
	}
	former := t.reportedTrackID
	if former == "" {
		former = tr.ID
	}
	t.clientSeq++
	t.reportedTrackID = tr.ID
	t.reportedPlaying = playing
	t.reportedPosMS = posMS
	t.reportedAt = now
	cmd := music.TogetherCommandReport{
		RoomID:       roomID,
		Type:         cmdType,
		PlayStatus:   togetherPlayStatus(playing),
		Progress:     posMS,
		FormerSongID: former,
		TargetSongID: tr.ID,
		ClientSeq:    t.clientSeq,
	}
	a.enqueueTogetherReport(func() error { return src.TogetherReportCommand(cmd) })
}

func (a *app) togetherQueueIDs(sourceID string) []string {
	var ids []string
	for _, tr := range a.pl.Queue() {
		if tr.Source == sourceID && tr.ShowID == "" && tr.ID != "" {
			ids = append(ids, tr.ID)
		}
	}
	return ids
}

func (a *app) togetherPlayMode() string {
	switch {
	case a.pl.Shuffle():
		return "RANDOM"
	case a.pl.Repeat() == player.RepeatOne:
		return "SINGLE_LOOP"
	default:
		return "ORDER_LOOP"
	}
}

func parseTogetherPlayMode(mode string) (bool, player.RepeatMode) {
	switch mode {
	case "RANDOM":
		return true, player.RepeatAll
	case "SINGLE_LOOP":
		return false, player.RepeatOne
	default:
		return false, player.RepeatAll
	}
}

func togetherPlayStatus(playing bool) string {
	if playing {
		return "PLAY"
	}
	return "PAUSE"
}

func (a *app) togetherPartnerName() string {
	r := a.together.room
	if r == nil {
		return ""
	}
	selfID := ""
	if a.together.lib != nil && a.together.lib.account != nil {
		selfID = a.together.lib.account.ID
	}
	for _, m := range r.Members {
		if m.ID != "" && m.ID != selfID && m.Name != "" {
			return m.Name
		}
	}
	return ""
}

func cloneTogetherRoom(r *music.TogetherRoom) *music.TogetherRoom {
	if r == nil {
		return nil
	}
	cp := *r
	cp.Members = slices.Clone(r.Members)
	cp.Tracks = slices.Clone(r.Tracks)
	cp.TrackIDs = slices.Clone(r.TrackIDs)
	if r.Command != nil {
		cmd := *r.Command
		cp.Command = &cmd
	}
	return &cp
}

// togetherButton is the player-bar control for Listen Together.
func (a *app) togetherButton(c *ui.Context) {
	if !a.canTogether() {
		return
	}
	p := a.pal
	color, label := p.muted, T("Listen Together")
	if a.togetherActive() {
		color, label = p.accent, T("Listen Together Active")
	}
	if barIconButton(c.Key("together"), iconTogether, 16, color, label).Clicked() {
		a.openTogetherDialog()
	}
}

// npTogetherButton is the Now Playing control for Listen Together.
func (a *app) npTogetherButton(c *ui.Context, accent ui.Color) {
	if !a.canTogether() {
		return
	}
	color, label := white.Alpha(0.7), T("Listen Together")
	if a.togetherActive() {
		color, label = accent, T("Listen Together Active")
	}
	if iconButton(c.Key("np-together"), iconTogether, 20, color, label).Clicked() {
		a.openTogetherDialog()
	}
}

// togetherDialog manages creating, joining, syncing and leaving a Listen Together room.
func (a *app) togetherDialog(c *ui.Context) {
	p := a.pal
	d := &a.together
	ui.DialogBase(c.Key("together-dialog"), &d.open, func(backdrop, panel ui.Element) {
		backdrop.Background(ui.RGBA(0, 0, 0, 0.35))
		panel.Width(410).Padding(24).Radius(18).Gap(14).
			Background(p.bg).Border(1, p.hairline).Shadow(0, 24, 60, -12, ui.RGBA(0, 0, 0, 0.4)).
			Transition(ui.ElementTransition{Animation: &ui.Snappy, Colors: true, Enter: &ui.Motion{Scale: 0.94}, Exit: &ui.Motion{Scale: 0.96}})

		active := a.togetherActive()
		ui.Row(c).AlignItems(ui.Center).Gap(10).Children(func() {
			tint := p.text
			if active {
				tint = p.accent
			}
			ui.Icon(c, iconTogether).Size(20, 20).TextColor(tint)
			ui.Text(c, T("Listen Together")).FontSize(17).FontWeight(700).Grow(1)
			if active {
				status := T("Waiting for friend…")
				if len(d.room.Members) >= 2 || d.room.Status == "together" || d.room.Status == "togetherOwner" {
					status = T("Synced")
				}
				ui.Box(c).Padding(4, 10).Radius(999).Background(p.accent.Alpha(0.14)).Children(func() {
					ui.Text(c, status).FontSize(11.5).FontWeight(600).TextColor(p.accent)
				})
			}
		})

		if active {
			a.togetherActiveContent(c, p)
		} else {
			a.togetherJoinOrCreateContent(c, p)
		}
	})
}

func (a *app) togetherActiveContent(c *ui.Context, p palette) {
	d := &a.together
	r := d.room
	ui.Text(c, T("Playback is synced with the room. Automix is turned off while listening together.")).
		FontSize(12.5).TextColor(p.muted).LineHeight(1.45)

	// Members list.
	if len(r.Members) > 0 {
		ui.Column(c).Gap(8).Padding(12).Radius(12).Background(p.hover.Over(p.bg)).Children(func() {
			ui.Text(c, T("Listeners")).FontSize(11.5).FontWeight(600).TextColor(p.muted)
			for _, m := range r.Members {
				ui.Row(c.Key(m.ID)).Gap(10).AlignItems(ui.Center).Children(func() {
					if m.ImageURL != "" {
						a.cover(c, m.ImageURL, 64, 28, 14)
					} else {
						ui.Box(c).Size(28, 28).Radius(14).Background(p.press).Center().Children(func() {
							ui.Icon(c, iconUser).Size(15, 15).TextColor(p.muted)
						})
					}
					name := m.Name
					if name == "" {
						name = m.ID
					}
					ui.Text(c, name).FontSize(13).FontWeight(500).SingleLine().Grow(1)
					if r.CreatorID != "" && m.ID == r.CreatorID {
						ui.Text(c, T("Host")).FontSize(11.5).TextColor(p.muted)
					}
				})
			}
		})
	}

	// Share invite link box.
	if r.ShareURL != "" || r.ShareText != "" {
		ui.Column(c).Gap(8).Padding(12).Radius(12).Background(p.hover.Over(p.bg)).Children(func() {
			ui.Text(c, T("Invite Link")).FontSize(11.5).FontWeight(600).TextColor(p.muted)
			displayURL := r.ShareURL
			if displayURL == "" {
				displayURL = r.ShareText
			}
			ui.Text(c, displayURL).FontSize(12).TextColor(p.text).SingleLine()
			ui.Row(c).Justify(ui.Start).Children(func() {
				if pillButton(c.Key("copy-invite"), iconCopy, T("Copy Invite Link"), p.accent, p.onAccent).Clicked() {
					share := r.ShareText
					if share == "" {
						share = r.ShareURL
					}
					if err := copyText(share); err == nil {
						a.toast = T("Invite link copied")
					}
				}
			})
		})
	}

	if d.err != "" {
		ui.Text(c, d.err).FontSize(12.5).TextColor(p.accent).LineHeight(1.4)
	}

	ui.Row(c).Gap(8).Justify(ui.End).Margin(4, 0, 0, 0).Children(func() {
		syncLabel := T("Sync Now")
		if d.busy && d.busyKind == "sync" {
			syncLabel = T("Syncing…")
		}
		syncBtn := pillButton(c.Key("together-sync"), iconRefresh, syncLabel, p.hover.Over(p.bg), p.text)
		if d.busy {
			syncBtn.Disabled(true).Opacity(0.5)
		}
		if syncBtn.Clicked() {
			a.syncTogetherNow()
		}

		leaveLabel := T("Leave Room")
		if a.isTogetherOwner() {
			leaveLabel = T("Disband Room")
		}
		if pillButton(c.Key("together-leave"), iconTogetherLeave, leaveLabel, p.accent, p.onAccent).Clicked() {
			a.leaveTogetherRoom()
		}

		if pillButton(c.Key("together-close"), nil, T("Close"), p.hover.Over(p.bg), p.text).Clicked() {
			d.open = false
		}
	})
}

func (a *app) togetherJoinOrCreateContent(c *ui.Context, p palette) {
	d := &a.together
	lib := a.togetherLib()
	ui.Text(c, T("Create a room to invite a friend, or paste a NetEase share link to join directly. Automix turns off automatically.")).
		FontSize(12.5).TextColor(p.muted).LineHeight(1.45)

	if lib != nil && lib.can("togetherCreate") {
		createLabel := T("Create Room")
		if d.busy && d.busyKind == "create" {
			createLabel = T("Creating…")
		}
		ui.Row(c).Children(func() {
			btn := pillButton(c.Key("together-create"), iconTogether, createLabel, p.accent, p.onAccent)
			if d.busy {
				btn.Disabled(true).Opacity(0.5)
			}
			if btn.Clicked() {
				a.createTogetherRoom()
			}
		})
	}

	if lib != nil && lib.can("togetherJoin") {
		ui.Box(c).Height(1).Background(p.hairline)
		ui.Column(c).Gap(8).Children(func() {
			ui.Text(c, T("Join with Invite Link")).FontSize(13).FontWeight(600)
			in := ui.TextInput(c.Key("together-invite"), &d.invite).Bind(&d.inviteInput).
				Placeholder(T("Paste invite link or share message")).Label(T("Invite Link")).FontSize(13.5).AutoFocus()
			if in.Submitted() {
				a.joinTogetherRoom()
			}
		})
	}

	if d.err != "" {
		ui.Text(c, d.err).FontSize(12.5).TextColor(p.accent).LineHeight(1.4)
	}

	ui.Row(c).Gap(10).Justify(ui.End).Margin(4, 0, 0, 0).Children(func() {
		if pillButton(c.Key("together-cancel"), nil, T("Cancel"), p.hover.Over(p.bg), p.text).Clicked() {
			d.open = false
		}
		if lib != nil && lib.can("togetherJoin") {
			joinLabel := T("Join Room")
			if d.busy && d.busyKind == "join" {
				joinLabel = T("Joining…")
			}
			joinBtn := pillButton(c.Key("together-join"), iconLink, joinLabel, p.accent, p.onAccent)
			if strings.TrimSpace(d.invite) == "" || d.busy {
				joinBtn.Disabled(true).Opacity(0.5)
			}
			if joinBtn.Clicked() {
				a.joinTogetherRoom()
			}
		}
	})
}
