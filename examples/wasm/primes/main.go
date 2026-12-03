// primes is a WASI program that counts primes for ever, one block a
// second, and keeps its progress in /state/checkpoint. The agent saves
// that file into the Run's status and restores it on the next machine, so
// the count goes on where it stopped when the Run moves between operating
// systems. Build: tinygo build -target=wasip1 -o primes.wasm .
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type state struct {
	Next   uint64   `json:"next"`
	Primes uint64   `json:"primes"`
	Last   uint64   `json:"last"`
	Steps  uint64   `json:"steps"`
	Hops   []string `json:"hops"`
}

const file = "/state/checkpoint"

func prime(n uint64) bool {
	if n < 2 {
		return false
	}
	for d := uint64(2); d*d <= n; d++ {
		if n%d == 0 {
			return false
		}
	}
	return true
}

func main() {
	var s state
	if b, err := os.ReadFile(file); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	if s.Next == 0 {
		s.Next = 2
	}
	where := os.Getenv("UNCONTAINED_OS") + "/" + os.Getenv("UNCONTAINED_MACHINE")
	if n := len(s.Hops); n == 0 || s.Hops[n-1] != where {
		s.Hops = append(s.Hops, where)
		if len(s.Hops) > 12 {
			s.Hops = s.Hops[len(s.Hops)-12:]
		}
		fmt.Printf("resumed at n=%d with %d primes; path %s\n", s.Next, s.Primes, strings.Join(s.Hops, " -> "))
	}
	limit, _ := strconv.Atoi(os.Getenv("PRIMES_STEPS"))
	fmt.Printf("build %s/%s on %s\n", runtime.GOOS, runtime.GOARCH, where)
	for n := 0; limit == 0 || n < limit; n++ {
		start := time.Now()
		for end := s.Next + 20000; s.Next < end; s.Next++ {
			if prime(s.Next) {
				s.Primes++
				s.Last = s.Next
			}
		}
		s.Steps++
		b, _ := json.Marshal(s)
		_ = os.WriteFile(file+".tmp", b, 0o644)
		_ = os.Rename(file+".tmp", file)
		fmt.Printf("step %d on %s: %d primes below %d, last %d\n", s.Steps, where, s.Primes, s.Next, s.Last)
		if d := time.Second - time.Since(start); d > 0 {
			time.Sleep(d)
		}
	}
}
