//go:build !windows

package main

import "keeplink/internal/client"

func runTray(_ *client.Client, doneCh <-chan struct{}) {
	<-doneCh
}
