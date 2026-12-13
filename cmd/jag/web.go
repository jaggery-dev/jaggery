package main

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"runtime"
	"syscall"
)

// serveWeb adds a listener on port to the agent's LAN server, so the shared
// names open without a port. Failing is not fatal: everything stays reachable
// on the agent port, and the caller tells the person how to fix it.
func serveWeb(server *http.Server, port int) error {
	listener, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return err
	}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, "warning: web port stopped:", err)
		}
	}()
	return nil
}

// webPortHint turns a failure to bind port 80 into the one thing to do about
// it. The names still work with :7373 meanwhile.
func webPortHint(err error) string {
	return portHint(err, "use http://jaggery.local:7373")
}

// portHint turns a failure to bind a low port into the one thing to do about
// it, then what works meanwhile.
func portHint(err error, meanwhile string) string {
	switch {
	case errors.Is(err, syscall.EACCES) && runtime.GOOS == "linux":
		exe, exeErr := os.Executable()
		if exeErr != nil {
			exe = "jag"
		}
		return fmt.Sprintf("Linux reserves ports below 1024 for root; let jag bind it with\n"+
			"             sudo setcap cap_net_bind_service=+ep %s\n"+
			"             until then, %s", exe, meanwhile)
	case errors.Is(err, syscall.EACCES):
		return "not permitted on this system; " + meanwhile
	case errors.Is(err, syscall.EADDRINUSE):
		return "another program already uses it; " + meanwhile
	default:
		return fmt.Sprintf("%v; %s", err, meanwhile)
	}
}
