package upstream

// processTree abstracts platform-specific child process tree cleanup.
type processTree interface {
	// terminateTree asks the process tree to exit (SIGTERM on Unix,
	// TerminateJobObject on Windows).
	terminateTree() error
	// forceKill unconditionally kills the process tree.
	forceKill() error
	// close releases any OS resources held by the tree handle.
	close()
}
