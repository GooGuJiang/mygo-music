package music

// TogetherMember is someone in a Listen Together room.
type TogetherMember struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	ImageURL string `json:"imageUrl,omitempty"`
}

// TogetherCommand is a playback command or state synced in a Listen Together room.
type TogetherCommand struct {
	Type         string `json:"type,omitempty"`
	PlayStatus   string `json:"playStatus,omitempty"` // PLAY or PAUSE
	Progress     int64  `json:"progress"`             // milliseconds
	FormerSongID string `json:"formerSongId,omitempty"`
	TargetSongID string `json:"targetSongId,omitempty"`
	ClientSeq    int64  `json:"clientSeq,omitempty"`
	ServerSeq    int64  `json:"serverSeq,omitempty"`
	UserID       string `json:"userId,omitempty"`
	Timestamp    int64  `json:"timestamp,omitempty"` // milliseconds since 1970, if known
}

// TogetherRoom is the current state of a Listen Together room.
type TogetherRoom struct {
	RoomID     string           `json:"roomId"`
	CreatorID  string           `json:"creatorId,omitempty"`
	Status     string           `json:"status,omitempty"` // waiting, together, togetherOwner, alone
	ShareURL   string           `json:"shareUrl,omitempty"`
	ShareText  string           `json:"shareText,omitempty"`
	Members    []TogetherMember `json:"members,omitempty"`
	Tracks     []Track          `json:"tracks,omitempty"`
	TrackIDs   []string         `json:"trackIds,omitempty"`
	PlayMode   string           `json:"playMode,omitempty"` // ORDER_LOOP, RANDOM, SINGLE_LOOP
	Version    string           `json:"version,omitempty"`
	Command    *TogetherCommand `json:"command,omitempty"`
	ServerTime int64            `json:"serverTime,omitempty"`
}

// TogetherCommandReport sends a local playback event to the room.
type TogetherCommandReport struct {
	RoomID       string `json:"roomId"`
	Type         string `json:"type"`
	PlayStatus   string `json:"playStatus"`
	Progress     int64  `json:"progress"`
	FormerSongID string `json:"formerSongId"`
	TargetSongID string `json:"targetSongId"`
	ClientSeq    int64  `json:"clientSeq"`
}

// TogetherListReport sends a local queue or play-mode change to the room.
type TogetherListReport struct {
	RoomID   string   `json:"roomId"`
	Type     string   `json:"type"`     // REPLACE, ADD, DELETE, PLAYMODE_CHANGE
	PlayMode string   `json:"playMode"` // ORDER_LOOP, RANDOM, SINGLE_LOOP
	TrackIDs []string `json:"trackIds"`
}

// Together is an optional interface for sources that support Listen Together rooms.
type Together interface {
	TogetherStatus() (*TogetherRoom, error)
	TogetherCreate(songID string) (*TogetherRoom, error)
	TogetherJoin(invite string) (*TogetherRoom, error)
	TogetherLeave(roomID string) error
	TogetherSync(roomID string, knownTrackIDs []string, notice bool) (*TogetherRoom, error)
	TogetherHeartbeat(roomID, songID, playStatus string, progress int64) error
	TogetherReportCommand(report TogetherCommandReport) error
	TogetherReportList(report TogetherListReport) error
}
