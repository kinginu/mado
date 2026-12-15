package main

import (
	"log/slog"
	"os"
	"os/signal"
	"runtime/pprof"
	"syscall"
)

// dumpGoroutinesOnSignal writes every goroutine's stack to stderr (the journal) on
// SIGUSR1, so a hub that stops answering can be inspected without stopping it:
// kill -USR1 $(systemctl --user show -p MainPID --value mado-hub).
func dumpGoroutinesOnSignal(log *slog.Logger) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGUSR1)
	go func() {
		for range ch {
			log.Info("goroutine dump requested")
			_ = pprof.Lookup("goroutine").WriteTo(os.Stderr, 1)
		}
	}()
}
