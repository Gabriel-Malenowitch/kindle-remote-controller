package main

import (
	"os"
	"strconv"
	"strings"
	"syscall"
)

// fecha descritores herdados que apontam pro /mnt/us (senão o modo USB não consegue desmontar)
func closeMntUsFds() {
	ents, _ := os.ReadDir("/proc/self/fd")
	for _, e := range ents {
		fd, err := strconv.Atoi(e.Name())
		if err != nil || fd <= 2 {
			continue
		}
		if t, err := os.Readlink("/proc/self/fd/" + e.Name()); err == nil && strings.HasPrefix(t, "/mnt/us") {
			syscall.Close(fd)
		}
	}
}
