package jobs

import (
	"log"
	"runtime/debug"
)

// runJobTick runs one background job tick under a recover: a panic
// in a timer goroutine would otherwise kill the whole process (and
// the self-rescheduling chain would never re-arm). The panic is
// logged with its stack and swallowed so the next tick still runs.
func runJobTick(name string, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[lite-jobs] %s tick panicked, recovered (next tick still runs): %v\n%s", name, r, debug.Stack())
		}
	}()
	fn()
}
