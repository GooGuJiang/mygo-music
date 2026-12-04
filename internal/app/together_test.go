package app

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"mygo-music/internal/music"
	"mygo-music/internal/player"
)

func togetherSong(id, name, artist string) music.Track {
	tr := song(id, name, artist)
	tr.Source = "fake"
	return tr
}

func clickRoleButton(t *testing.T, view *ui.Tester, label string) {
	t.Helper()
	btn, ok := view.AccessByRole(ui.RoleButton, label)
	if !ok {
		t.Fatalf("missing button %q", label)
	}
	r := btn.Bounds
	view.ClickAt(r.X+r.W/2, r.Y+r.H/2)
}

func enableTogether(a *app) *fakeSource {
	f := fake(a)
	for _, name := range []string{
		"togetherStatus", "togetherCreate", "togetherJoin", "togetherLeave",
		"togetherSync", "togetherHeartbeat", "togetherReportCommand", "togetherReportList",
	} {
		f.caps[name] = true
	}
	a.libs[0].caps = probeCaps(f)
	a.libs[0].account = &music.Account{ID: "1001", Name: "Alice"}
	a.pl.Automix = func() bool { return a.settings.Automix && !a.togetherActive() }
	a.pl.Changed = func() {
		a.keepSession()
		a.syncCaptions()
		a.onTogetherPlayerChanged()
	}
	return f
}

// Joining via a pasted NetEase share link syncs playback and turns Automix off.
func TestTogetherJoinLinkSyncsAndDisablesAutomix(t *testing.T) {
	prevSync := togetherSyncInterval
	togetherSyncInterval = 0
	defer func() { togetherSyncInterval = prevSync }()

	a := newTestApp()
	defer a.pl.CloseDemucs()
	defer a.clearTogetherRoom("")
	ch := posts(a)
	f := enableTogether(a)
	a.settings.Automix = true

	var gotInvite string
	f.togetherJoin = func(invite string) (*music.TogetherRoom, error) {
		gotInvite = invite
		return &music.TogetherRoom{
			RoomID:    "room_abc",
			CreatorID: "5046134704",
			Status:    "together",
			Members: []music.TogetherMember{
				{ID: "5046134704", Name: "Bob"},
				{ID: "1001", Name: "Alice"},
			},
			Tracks:   []music.Track{togetherSong("366577", "Song A", "Artist A"), togetherSong("888", "Song B", "Artist B")},
			TrackIDs: []string{"366577", "888"},
			PlayMode: "ORDER_LOOP",
			Version:  `[{"userId":5046134704,"version":1}]`,
			Command: &music.TogetherCommand{
				Type:         "PLAY",
				PlayStatus:   "PAUSE",
				Progress:     42000,
				FormerSongID: "366577",
				TargetSongID: "888",
				ServerSeq:    5,
				UserID:       "5046134704",
			},
		}, nil
	}

	view := ui.NewTester(a.view, 1180, 780)
	settled(view)

	// Open the Listen Together dialog from the player bar button.
	clickRoleButton(t, view, T("Listen Together"))
	settled(view)
	until(t, ch, func() bool { return !a.together.checking })
	settled(view)
	if !a.together.open {
		t.Fatal("Listen Together dialog did not open")
	}

	// Paste a full NetEase share message and join.
	shareMsg := "我的耳机分你一半，和我一起听歌吧～快点开看看 https://163cn.tv/bmvfp4g5 (@网易云音乐 )"
	a.together.invite = shareMsg
	settled(view)
	clickRoleButton(t, view, T("Join Room"))
	until(t, ch, a.togetherActive)
	settled(view)

	if gotInvite != shareMsg {
		t.Fatalf("joined with %q, want %q", gotInvite, shareMsg)
	}
	if a.settings.Automix {
		t.Fatal("Automix was not disabled when joining Listen Together")
	}
	if a.pl.Automix() {
		t.Fatal("player Automix callback stayed active during Listen Together")
	}
	if cur := a.pl.Current(); cur == nil || cur.ID != "888" {
		t.Fatalf("synced current track = %v, want 888", cur)
	}
	if a.pl.Position() != 42*time.Second {
		t.Fatalf("synced position = %v, want 42s", a.pl.Position())
	}
	if got := len(a.pl.Queue()); got != 2 {
		t.Fatalf("synced queue length = %d, want 2", got)
	}

	// Close dialog and verify Automix cannot be re-enabled from the player bar during Listen Together.
	clickRoleButton(t, view, T("Close"))
	settled(view)
	if dolbySupported {
		clickRoleButton(t, view, T("Enable Automix"))
		settled(view)
		if a.settings.Automix {
			t.Fatal("Automix was re-enabled while Listen Together is active")
		}
	}
}

// Creating a room turns Automix off, pushes the current queue, copies the share link, and disbands cleanly.
func TestTogetherCreateCopyAndDisband(t *testing.T) {
	prevSync := togetherSyncInterval
	togetherSyncInterval = 0
	defer func() { togetherSyncInterval = prevSync }()

	var copied string
	prevCopy := copyText
	copyText = func(text string) error { copied = text; return nil }
	defer func() { copyText = prevCopy }()

	a := newTestApp()
	defer a.pl.CloseDemucs()
	defer a.clearTogetherRoom("")
	ch := posts(a)
	f := enableTogether(a)
	a.settings.Automix = true
	a.pl.Cue([]music.Track{togetherSong("101", "First", "A"), togetherSong("102", "Second", "B")})

	listReported := make(chan music.TogetherListReport, 4)
	cmdReported := make(chan music.TogetherCommandReport, 4)
	leftRoom := make(chan string, 2)

	f.togetherCreate = func(songID string) (*music.TogetherRoom, error) {
		if songID != "101" {
			t.Errorf("create songID = %q, want 101", songID)
		}
		return &music.TogetherRoom{
			RoomID:    "room_owner_1",
			CreatorID: "1001",
			Status:    "waiting",
			ShareURL:  "https://163cn.tv/owner1",
			ShareText: "我的耳机分你一半，和我一起听歌吧～快点开看看 https://163cn.tv/owner1 (@网易云音乐)",
			Members:   []music.TogetherMember{{ID: "1001", Name: "Alice"}},
		}, nil
	}
	f.togetherReportList = func(r music.TogetherListReport) error {
		listReported <- r
		return nil
	}
	f.togetherReportCommand = func(r music.TogetherCommandReport) error {
		cmdReported <- r
		return nil
	}
	f.togetherLeave = func(roomID string) error {
		leftRoom <- roomID
		return nil
	}

	view := ui.NewTester(a.view, 1180, 780)
	settled(view)

	clickRoleButton(t, view, T("Listen Together"))
	settled(view)
	until(t, ch, func() bool { return !a.together.checking })
	settled(view)

	clickRoleButton(t, view, T("Create Room"))
	until(t, ch, a.togetherActive)
	settled(view)

	if a.settings.Automix {
		t.Fatal("Automix was not turned off on room creation")
	}
	list := wait(t, listReported, "initial list report")
	if !slices.Equal(list.TrackIDs, []string{"101", "102"}) {
		t.Fatalf("reported track IDs = %v, want [101 102]", list.TrackIDs)
	}
	cmd := wait(t, cmdReported, "initial command report")
	if cmd.TargetSongID != "101" || cmd.RoomID != "room_owner_1" {
		t.Fatalf("unexpected initial command report: %+v", cmd)
	}

	// Copy invite link copies full share text.
	clickRoleButton(t, view, T("Copy Invite Link"))
	settled(view)
	if copied == "" || copied != a.together.room.ShareText {
		t.Fatalf("copied = %q, want %q", copied, a.together.room.ShareText)
	}

	// Disband room leaves on server and clears local state.
	clickRoleButton(t, view, T("Disband Room"))
	settled(view)
	if a.togetherActive() {
		t.Fatal("room stayed active after clicking Disband Room")
	}
	if id := wait(t, leftRoom, "leave room"); id != "room_owner_1" {
		t.Fatalf("left room %q, want room_owner_1", id)
	}
}

// Remote playback updates apply cleanly without echoing back, while local changes push to the room.
func TestTogetherBidirectionalSyncAndRemoteEnd(t *testing.T) {
	prevSync := togetherSyncInterval
	togetherSyncInterval = 0
	defer func() { togetherSyncInterval = prevSync }()

	a := newTestApp()
	defer a.pl.CloseDemucs()
	defer a.clearTogetherRoom("")
	ch := posts(a)
	f := enableTogether(a)
	a.pl.Cue([]music.Track{togetherSong("1", "One", "A"), togetherSong("2", "Two", "B")})

	cmds := make(chan music.TogetherCommandReport, 8)
	lists := make(chan music.TogetherListReport, 8)
	f.togetherReportCommand = func(r music.TogetherCommandReport) error {
		cmds <- r
		return nil
	}
	f.togetherReportList = func(r music.TogetherListReport) error {
		lists <- r
		return nil
	}

	a.enterTogetherRoom(a.libs[0], &music.TogetherRoom{
		RoomID:    "r_sync",
		CreatorID: "2002",
		Status:    "together",
		Members:   []music.TogetherMember{{ID: "2002", Name: "Bob"}, {ID: "1001", Name: "Alice"}},
		TrackIDs:  []string{"1", "2"},
		PlayMode:  "ORDER_LOOP",
		Version:   `[{"userId":2002,"version":1}]`,
	}, false)

	// Remote command switches track and seeks without echoing a local report back.
	a.applyTogetherRoom(&music.TogetherRoom{
		RoomID:    "r_sync",
		CreatorID: "2002",
		Status:    "together",
		Members:   []music.TogetherMember{{ID: "2002", Name: "Bob"}, {ID: "1001", Name: "Alice"}},
		TrackIDs:  []string{"1", "2"},
		PlayMode:  "SINGLE_LOOP",
		Version:   `[{"userId":2002,"version":1}]`,
		Command: &music.TogetherCommand{
			Type:         "GOTO",
			PlayStatus:   "PAUSE",
			Progress:     25000,
			FormerSongID: "1",
			TargetSongID: "2",
			ServerSeq:    10,
			UserID:       "2002",
		},
	}, false)

	if cur := a.pl.Current(); cur == nil || cur.ID != "2" {
		t.Fatalf("after remote GOTO, current = %v, want 2", cur)
	}
	if a.pl.Repeat() != player.RepeatOne {
		t.Fatalf("after remote SINGLE_LOOP, repeat = %v, want RepeatOne", a.pl.Repeat())
	}
	if len(cmds) != 0 || len(lists) != 0 {
		t.Fatalf("remote apply echoed %d commands and %d lists", len(cmds), len(lists))
	}

	// Local track switch and play mode toggle push updates to the room.
	a.pl.Jump(0)
	cmd := wait(t, cmds, "local track change command")
	if cmd.Type != "GOTO" || cmd.TargetSongID != "1" {
		t.Fatalf("unexpected local command: %+v", cmd)
	}
	a.pl.ToggleShuffle()
	list := wait(t, lists, "local play mode list report")
	if list.Type != "PLAYMODE_CHANGE" {
		t.Fatalf("expected PLAYMODE_CHANGE, got %+v", list)
	}

	// Remote room termination clears local state.
	var sawNotice bool
	f.togetherSync = func(roomID string, known []string, notice bool) (*music.TogetherRoom, error) {
		sawNotice = notice
		return &music.TogetherRoom{RoomID: roomID, Status: "alone"}, nil
	}
	a.syncTogetherNow()
	until(t, ch, func() bool { return !a.togetherActive() })
	if !sawNotice {
		t.Fatal("manual Sync Now did not request sync/notice")
	}
}

// Regressions: drift past 30s stays compensated, remote queue edits keep current playback,
// partner arrival pushes live progress, and list reports precede command reports.
func TestTogetherSyncRegressions(t *testing.T) {
	prevSync := togetherSyncInterval
	togetherSyncInterval = 0
	defer func() { togetherSyncInterval = prevSync }()

	// 1. Drift past 30s must still be compensated (previously dropped to 0 after 30s).
	cmd := &music.TogetherCommand{
		PlayStatus: "PLAY",
		Progress:   10_000,
		Timestamp:  1_000_000,
	}
	pos := togetherTargetPosition(cmd, 1_065_000, 200*time.Second)
	if pos != 75*time.Second {
		t.Fatalf("target position with 65s drift = %v, want 75s", pos)
	}

	// 2. Partner arrival pushes live progress even when queue was already uploaded,
	// and list reports execute before command reports in order.
	a := newTestApp()
	defer a.pl.CloseDemucs()
	defer a.clearTogetherRoom("")
	posts(a)
	f := enableTogether(a)
	a.pl.Cue([]music.Track{togetherSong("1", "One", "A"), togetherSong("2", "Two", "B")})
	a.pl.Hold(55 * time.Second)

	events := make(chan string, 8)
	f.togetherReportList = func(r music.TogetherListReport) error {
		events <- "list:" + r.Type
		return nil
	}
	f.togetherReportCommand = func(r music.TogetherCommandReport) error {
		events <- "cmd:" + r.Type
		return nil
	}

	a.enterTogetherRoom(a.libs[0], &music.TogetherRoom{
		RoomID:    "r_owner",
		CreatorID: "1001",
		Status:    "waiting",
		Members:   []music.TogetherMember{{ID: "1001", Name: "Alice"}},
		TrackIDs:  []string{"1", "2"},
	}, true)
	a.pushTogetherState(true)
	if got := wait(t, events, "initial list"); got != "list:REPLACE" {
		t.Fatalf("first event = %q, want list:REPLACE", got)
	}
	if got := wait(t, events, "initial command"); got != "cmd:PROGRESS" {
		t.Fatalf("second event = %q, want cmd:PROGRESS", got)
	}

	// Friend joins while queue already has tracks: owner still pushes live PROGRESS.
	a.applyTogetherRoom(&music.TogetherRoom{
		RoomID:    "r_owner",
		CreatorID: "1001",
		Status:    "togetherOwner",
		Members:   []music.TogetherMember{{ID: "1001", Name: "Alice"}, {ID: "2002", Name: "Bob"}},
		TrackIDs:  []string{"1", "2"},
		Version:   `[{"userId":1001,"version":1}]`,
	}, false)
	if got := wait(t, events, "partner join progress"); got != "cmd:PROGRESS" {
		t.Fatalf("partner join event = %q, want cmd:PROGRESS", got)
	}

	// 3. Remote queue edit adding a track keeps the currently playing song's position intact.
	a.applyTogetherRoom(&music.TogetherRoom{
		RoomID:    "r_owner",
		CreatorID: "1001",
		Status:    "togetherOwner",
		Members:   []music.TogetherMember{{ID: "1001", Name: "Alice"}, {ID: "2002", Name: "Bob"}},
		Tracks:    []music.Track{togetherSong("1", "One", "A"), togetherSong("2", "Two", "B"), togetherSong("3", "Three", "C")},
		TrackIDs:  []string{"1", "2", "3"},
		Version:   `[{"userId":1001,"version":1},{"userId":2002,"version":1}]`,
	}, false)
	if len(a.pl.Queue()) != 3 {
		t.Fatalf("queue length after remote add = %d, want 3", len(a.pl.Queue()))
	}
	if a.pl.Position() != 55*time.Second {
		t.Fatalf("position restarted after remote queue add: got %v, want 55s", a.pl.Position())
	}
}

// Regression: switching tracks or playlists locally must never snap back to stale in-flight sync results.
func TestTogetherLocalSwitchNeverSnapsBack(t *testing.T) {
	prevSync := togetherSyncInterval
	prevHold := togetherLocalHoldWindow
	togetherSyncInterval = 0
	togetherLocalHoldWindow = 2 * time.Second
	defer func() {
		togetherSyncInterval = prevSync
		togetherLocalHoldWindow = prevHold
	}()

	a := newTestApp()
	defer a.pl.CloseDemucs()
	defer a.clearTogetherRoom("")
	ch := posts(a)
	f := enableTogether(a)
	a.pl.Cue([]music.Track{togetherSong("1", "One", "A"), togetherSong("2", "Two", "B")})

	pollStarted := make(chan struct{}, 1)
	releasePoll := make(chan struct{})
	pollCalls := 0
	f.togetherSync = func(roomID string, known []string, notice bool) (*music.TogetherRoom, error) {
		pollCalls++
		if pollCalls == 1 {
			pollStarted <- struct{}{}
			<-releasePoll
		}
		// Stale server snapshot still pointing at track 1 from partner.
		return &music.TogetherRoom{
			RoomID:    roomID,
			CreatorID: "2002",
			Status:    "together",
			Members:   []music.TogetherMember{{ID: "2002", Name: "Bob"}, {ID: "1001", Name: "Alice"}},
			Tracks:    []music.Track{togetherSong("1", "One", "A"), togetherSong("2", "Two", "B")},
			TrackIDs:  []string{"1", "2"},
			PlayMode:  "ORDER_LOOP",
			Version:   `[{"userId":2002,"version":1}]`,
			Command: &music.TogetherCommand{
				Type:         "PLAY",
				PlayStatus:   "PLAY",
				Progress:     12000,
				FormerSongID: "1",
				TargetSongID: "1",
				ServerSeq:    11,
				UserID:       "2002",
			},
		}, nil
	}

	reportDone := make(chan struct{}, 4)
	f.togetherReportCommand = func(r music.TogetherCommandReport) error {
		reportDone <- struct{}{}
		return nil
	}

	a.enterTogetherRoom(a.libs[0], &music.TogetherRoom{
		RoomID:    "r_snap",
		CreatorID: "2002",
		Status:    "together",
		Members:   []music.TogetherMember{{ID: "2002", Name: "Bob"}, {ID: "1001", Name: "Alice"}},
		TrackIDs:  []string{"1", "2"},
		PlayMode:  "ORDER_LOOP",
		Version:   `[{"userId":2002,"version":1}]`,
	}, false)

	// Start a background poll BEFORE the user switches tracks.
	a.pollTogetherSync(a.together.gen, false, false)
	<-pollStarted

	// While that poll is in flight, the user switches locally to track 2.
	a.pl.Jump(1)
	wait(t, reportDone, "local jump command report")

	// Now the stale poll returns with track 1: playback must stay on track 2.
	close(releasePoll)
	until(t, ch, func() bool { return !a.together.syncInFlight && a.together.reportsPending == 0 })

	if cur := a.pl.Current(); cur == nil || cur.ID != "2" {
		t.Fatalf("player snapped back after local switch: current = %v, want 2", cur)
	}

	// Another background poll during the hold window must be skipped entirely.
	a.pollTogetherSync(a.together.gen, false, false)
	if pollCalls != 1 {
		t.Fatalf("background poll ran during local hold window: calls = %d, want 1", pollCalls)
	}

	// Even after the hold window, a self-echo matching clientSeq with empty userId must not snap back.
	a.together.localHoldUntil = time.Time{}
	a.applyTogetherRoom(&music.TogetherRoom{
		RoomID:   "r_snap",
		Status:   "together",
		TrackIDs: []string{"1", "2"},
		Version:  `[{"userId":2002,"version":1}]`,
		Command: &music.TogetherCommand{
			Type:         "GOTO",
			PlayStatus:   "PLAY",
			Progress:     0,
			TargetSongID: "2",
			ClientSeq:    a.together.clientSeq,
			ServerSeq:    12,
		},
	}, false)
	if a.together.lastServerSeq != 12 {
		t.Fatalf("self command echo did not advance lastServerSeq: got %d, want 12", a.together.lastServerSeq)
	}
}

// Restarting the app automatically rejoins an active Listen Together room, syncs playback, and disables Automix.
func TestTogetherRestoreAfterRestart(t *testing.T) {
	prevSync := togetherSyncInterval
	togetherSyncInterval = 0
	defer func() { togetherSyncInterval = prevSync }()

	a := newTestApp()
	defer a.pl.CloseDemucs()
	defer a.clearTogetherRoom("")
	ch := posts(a)
	f := enableTogether(a)
	a.libs[0].account = nil
	a.libs[0].accountAsked = false
	a.settings.Automix = true
	a.settings.TogetherSource = "fake"
	a.settings.TogetherRoom = "room_restored"

	f.account = func() (*music.Account, error) {
		return &music.Account{ID: "1001", Name: "Alice"}, nil
	}
	f.togetherStatus = func() (*music.TogetherRoom, error) {
		return &music.TogetherRoom{
			RoomID:    "room_restored",
			CreatorID: "2002",
			Status:    "together",
			Members:   []music.TogetherMember{{ID: "2002", Name: "Bob"}, {ID: "1001", Name: "Alice"}},
			Tracks:    []music.Track{togetherSong("55", "Restored Song", "Artist")},
			TrackIDs:  []string{"55"},
			PlayMode:  "ORDER_LOOP",
			Version:   `[{"userId":2002,"version":2}]`,
			Command: &music.TogetherCommand{
				Type:         "PROGRESS",
				PlayStatus:   "PAUSE",
				Progress:     63000,
				FormerSongID: "55",
				TargetSongID: "55",
				ServerSeq:    20,
				UserID:       "2002",
			},
		}, nil
	}

	a.loadAccount(a.libs[0])
	until(t, ch, a.togetherActive)

	if a.together.room.RoomID != "room_restored" {
		t.Fatalf("restored room = %q, want room_restored", a.together.room.RoomID)
	}
	if a.settings.Automix {
		t.Fatal("Automix was not disabled after restoring Listen Together")
	}
	if cur := a.pl.Current(); cur == nil || cur.ID != "55" {
		t.Fatalf("restored track = %v, want 55", cur)
	}
	if a.pl.Position() != 63*time.Second {
		t.Fatalf("restored position = %v, want 63s", a.pl.Position())
	}
	if a.toast != T("Restored Listen Together") {
		t.Fatalf("toast = %q, want %q", a.toast, T("Restored Listen Together"))
	}
}

// Regression: opening the Listen Together dialog or clicking Sync Now must not restart
// the currently playing song from 0:00 when the server still holds an older command.
func TestTogetherOpenDialogNeverRestartsPlayback(t *testing.T) {
	prevSync := togetherSyncInterval
	togetherSyncInterval = 0
	defer func() { togetherSyncInterval = prevSync }()

	a := newTestApp()
	defer a.pl.CloseDemucs()
	defer a.clearTogetherRoom("")
	ch := posts(a)
	f := enableTogether(a)
	a.pl.Cue([]music.Track{togetherSong("77", "Playing Song", "Artist")})
	a.pl.Hold(68 * time.Second)

	staleCmd := &music.TogetherCommand{
		Type:         "PLAY",
		PlayStatus:   "PLAY",
		Progress:     0,
		FormerSongID: "77",
		TargetSongID: "77",
		ServerSeq:    15,
		UserID:       "2002",
	}
	f.togetherSync = func(roomID string, known []string, notice bool) (*music.TogetherRoom, error) {
		return &music.TogetherRoom{
			RoomID:    roomID,
			CreatorID: "2002",
			Status:    "together",
			Members:   []music.TogetherMember{{ID: "2002", Name: "Bob"}, {ID: "1001", Name: "Alice"}},
			Tracks:    []music.Track{togetherSong("77", "Playing Song", "Artist")},
			TrackIDs:  []string{"77"},
			PlayMode:  "ORDER_LOOP",
			Version:   `[{"userId":2002,"version":1}]`,
			Command:   staleCmd,
		}, nil
	}

	a.enterTogetherRoom(a.libs[0], &music.TogetherRoom{
		RoomID:    "r_open",
		CreatorID: "2002",
		Status:    "together",
		Members:   []music.TogetherMember{{ID: "2002", Name: "Bob"}, {ID: "1001", Name: "Alice"}},
		TrackIDs:  []string{"77"},
		PlayMode:  "ORDER_LOOP",
		Version:   `[{"userId":2002,"version":1}]`,
	}, false)
	a.markCommandApplied(staleCmd)

	view := ui.NewTester(a.view, 1180, 780)
	settled(view)

	// Clicking the Listen Together button while active must not seek back to 0:00.
	clickRoleButton(t, view, T("Listen Together Active"))
	settled(view)
	until(t, ch, func() bool { return !a.together.syncInFlight })
	settled(view)
	if a.pl.Position() != 68*time.Second {
		t.Fatalf("opening dialog restarted playback: pos = %v, want 68s", a.pl.Position())
	}

	// Clicking Sync Now when server still has the same stale 0:00 command must not restart either.
	clickRoleButton(t, view, T("Sync Now"))
	settled(view)
	until(t, ch, func() bool { return !a.together.syncInFlight })
	settled(view)
	if a.pl.Position() != 68*time.Second {
		t.Fatalf("Sync Now restarted playback on stale command: pos = %v, want 68s", a.pl.Position())
	}
}

// The Listen Together icon only appears when the active source supports Listen Together.
func TestTogetherIconHiddenForOtherSources(t *testing.T) {
	a := newTestApp()
	defer a.pl.CloseDemucs()
	defer a.clearTogetherRoom("")

	// Active source is a normal source without Listen Together, while a NetEase source is also installed.
	netease := newFakeSource("netease")
	for _, name := range []string{"togetherJoin", "togetherCreate", "togetherStatus"} {
		netease.caps[name] = true
	}
	neteaseLib := addFake(a, netease)

	view := ui.NewTester(a.view, 1180, 780)
	settled(view)
	if _, ok := view.AccessByRole(ui.RoleButton, T("Listen Together")); ok {
		t.Fatal("Listen Together button showed while another source was active")
	}

	// Switching to the NetEase source makes the Listen Together icon appear.
	a.library = neteaseLib
	settled(view)
	if _, ok := view.AccessByRole(ui.RoleButton, T("Listen Together")); !ok {
		t.Fatal("Listen Together button did not show when NetEase source became active")
	}
}

// An open Listen Together dialog while paused asks for no extra frames once settled.
func TestTogetherDialogFrameBudget(t *testing.T) {
	prevSync := togetherSyncInterval
	togetherSyncInterval = 0
	defer func() { togetherSyncInterval = prevSync }()

	a := newTestApp()
	defer a.pl.CloseDemucs()
	defer a.clearTogetherRoom("")
	ch := posts(a)
	enableTogether(a)
	a.pl.Cue([]music.Track{togetherSong("1", "One", "A")})

	view := ui.NewTester(a.view, 1180, 780)
	settled(view)
	clickRoleButton(t, view, T("Listen Together"))
	settled(view)
	until(t, ch, func() bool { return !a.together.checking })
	settled(view)
	view.Advance(2 * time.Second)
	if view.FramePending() {
		t.Error("open Listen Together dialog asks for frames while idle")
	}
}
