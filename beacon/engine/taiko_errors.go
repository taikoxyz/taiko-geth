package engine

// Errors of an Etna payload build. A build happens before forkchoiceUpdated
// answers, so its failure is reported there.
var (
	// CannotBuildOnParent tells the driver that the state of the parent is gone,
	// so that building on it cannot succeed later either.
	CannotBuildOnParent = &EngineAPIError{code: -38100, msg: "cannot build on parent"}

	// PayloadBuildFailed is any other failure to build the requested payload.
	PayloadBuildFailed = &EngineAPIError{code: -32603, msg: "missing payload"}
)
