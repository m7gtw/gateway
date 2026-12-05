package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/m7gtw/gateway/internal/loadprobe"
)

func main() {
	options := loadprobe.Options{}
	flag.IntVar(&options.Requests, "requests", 200, "bounded synthetic requests (1..10000)")
	flag.IntVar(&options.Concurrency, "concurrency", 8, "workers (1..32)")
	flag.IntVar(&options.StreamPercent, "stream-percent", 50, "SSE percentage (0..100)")
	flag.IntVar(&options.PayloadBytes, "payload-bytes", 512, "synthetic prompt bytes (1..65536)")
	flag.IntVar(&options.DestinationConcurrency, "destination-concurrency", 4, "process-local provider slots (1..32)")
	flag.IntVar(&options.FailureEvery, "failure-every", 0, "synthetic 503 every N provider calls; 0 disables")
	flag.DurationVar(&options.ProviderDelay, "provider-delay", 2*time.Millisecond, "synthetic delay per JSON/SSE phase (0..1s)")
	flag.Parse()
	report, err := loadprobe.Run(context.Background(), options)
	if encodeErr := json.NewEncoder(os.Stdout).Encode(report); encodeErr != nil {
		fmt.Fprintln(os.Stderr, encodeErr)
		os.Exit(1)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
