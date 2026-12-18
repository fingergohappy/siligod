package version

// Build metadata (overrideable via -ldflags "-X ...").
var (
	Version         = "0.1.0-dev"
	ProtocolVersion = 1
	Commit          = "dev"
	BuildTime       = "unknown"
)
