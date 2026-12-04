package plugin

import (
	"os"
	"path/filepath"
	"testing"

	"mygo-music/internal/music"
)

// A plugin exporting Listen Together functions satisfies music.Together and stamps returned tracks.
func TestPluginTogetherBridge(t *testing.T) {
	dir := t.TempDir()
	data := t.TempDir()
	manifest := `{"id":"demo","name":"Demo","main":"index.js","playback":"stream"}`
	code := `
export function togetherStatus() {
  return { roomId: "r1", status: "waiting", tracks: [{ id: "10", name: "Song", album: { id: "1", name: "A" }, duration: 1000 }] };
}
export function togetherCreate({ songId }) {
  return { roomId: "r2", creatorId: "u1", status: "waiting", shareUrl: "https://163cn.tv/abc", shareText: "share " + songId };
}
export function togetherJoin({ invite }) {
  return { roomId: "r3", status: "together", shareText: invite, tracks: [{ id: "20", name: "Joined", album: { id: "2", name: "B" }, duration: 2000 }] };
}
export function togetherSync({ roomId, knownTrackIds }) {
  return { roomId, status: "together", trackIds: knownTrackIds, tracks: [{ id: "30", name: "Synced", album: { id: "3", name: "C" }, duration: 3000 }] };
}
export function togetherLeave({ roomId }) {
  if (!roomId) throw new Error("missing roomId");
}
export function togetherHeartbeat({ roomId, songId, playStatus, progress }) {
  if (roomId !== "r3" || songId !== "20" || playStatus !== "PLAY" || progress !== 5000) throw new Error("bad heartbeat");
}
export function togetherReportCommand(cmd) {
  if (cmd.roomId !== "r3" || cmd.type !== "PAUSE") throw new Error("bad cmd");
}
export function togetherReportList(list) {
  if (list.roomId !== "r3" || list.playMode !== "RANDOM") throw new Error("bad list");
}
`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.js"), []byte(code), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := Load(dir, data)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	for _, capName := range []string{"togetherStatus", "togetherCreate", "togetherJoin", "togetherLeave", "togetherSync", "togetherHeartbeat", "togetherReportCommand", "togetherReportList"} {
		if !p.Can(capName) {
			t.Fatalf("expected Can(%q) to be true", capName)
		}
	}
	st, err := p.TogetherStatus()
	if err != nil || st == nil || len(st.Tracks) != 1 || st.Tracks[0].Source != "demo" {
		t.Fatalf("TogetherStatus = %+v, %v", st, err)
	}
	cr, err := p.TogetherCreate("99")
	if err != nil || cr.RoomID != "r2" || cr.ShareText != "share 99" {
		t.Fatalf("TogetherCreate = %+v, %v", cr, err)
	}
	jn, err := p.TogetherJoin("https://163cn.tv/bmvfp4g5")
	if err != nil || jn.RoomID != "r3" || len(jn.Tracks) != 1 || jn.Tracks[0].Source != "demo" {
		t.Fatalf("TogetherJoin = %+v, %v", jn, err)
	}
	sy, err := p.TogetherSync("r3", []string{"20"}, true)
	if err != nil || sy == nil || len(sy.Tracks) != 1 || sy.Tracks[0].Source != "demo" {
		t.Fatalf("TogetherSync = %+v, %v", sy, err)
	}
	if err := p.TogetherHeartbeat("r3", "20", "PLAY", 5000); err != nil {
		t.Fatalf("TogetherHeartbeat: %v", err)
	}
	if err := p.TogetherReportCommand(music.TogetherCommandReport{RoomID: "r3", Type: "PAUSE"}); err != nil {
		t.Fatalf("TogetherReportCommand: %v", err)
	}
	if err := p.TogetherReportList(music.TogetherListReport{RoomID: "r3", PlayMode: "RANDOM"}); err != nil {
		t.Fatalf("TogetherReportList: %v", err)
	}
	if err := p.TogetherLeave("r3"); err != nil {
		t.Fatalf("TogetherLeave: %v", err)
	}
}
