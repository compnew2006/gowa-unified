package service

import (
	"log"
	"runtime/debug"
)

// runBackgroundTick runs one background loop iteration (rating
// retry, schedule grant sweep, event ingest/purge, away-reply
// timer) under a recover: a panic in a background goroutine would
// otherwise kill the whole process. The panic is logged with its
// stack and swallowed so the loop keeps ticking.
func runBackgroundTick(name string, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("lite %s: background tick panicked, recovered (loop continues): %v\n%s", name, r, debug.Stack())
		}
	}()
	fn()
}
