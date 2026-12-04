//go:build !unix

package main

import "os"

func maxRSSKiB(*os.ProcessState) int64 { return 0 }
func selfMaxRSSKiB() int64             { return 0 }
