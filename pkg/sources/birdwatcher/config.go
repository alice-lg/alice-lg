package birdwatcher

import "time"

// Config contains all configuration attributes
// for a birdwatcher based source.
type Config struct {
	ID   string
	Name string

	// How long a request waits for the response headers, read from
	// response_timeout in seconds; zero leaves the wait unlimited.
	ResponseTimeout time.Duration

	API             string `ini:"api"`
	Timezone        string `ini:"timezone"`
	ServerTime      string `ini:"servertime"`
	ServerTimeShort string `ini:"servertime_short"`
	ServerTimeExt   string `ini:"servertime_ext"`
	ShowLastReboot  bool   `ini:"show_last_reboot"`

	Type                    string `ini:"type"`
	MainTable               string `ini:"main_table"`
	MainTable4              string `ini:"main_table4"`
	MainTable6              string `ini:"main_table6"`
	PeerTableOnly           bool   `ini:"peer_table_only"`
	PeerTablePrefix         string `ini:"peer_table_prefix"`
	PipeProtocolPrefix      string `ini:"pipe_protocol_prefix"`
	AltPipeProtocolPrefix   string `ini:"alt_pipe_protocol_prefix"`
	AltPipeProtocolSuffix   string `ini:"alt_pipe_protocol_suffix"`
	NeighborsRefreshTimeout int    `ini:"neighbors_refresh_timeout"`

	StreamParserThrottle int
}
