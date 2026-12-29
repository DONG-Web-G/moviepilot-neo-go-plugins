package main

import "github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"

// Plugin log indirection: production forwards to the shared SDK structured
// logger, while tests swap these to assert WARN/ERROR classification without
// touching the SDK's process-global logger.
var (
	logInfo  = pluginsdk.LogInfo
	logWarn  = pluginsdk.LogWarn
	logError = pluginsdk.LogError
)
