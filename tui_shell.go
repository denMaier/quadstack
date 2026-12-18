package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/term"
)

// attachShell connects this terminal to a shell inside a container until the shell ends. It
// runs while the TUI is suspended.
func attachShell(podman *Podman, container string) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fmt.Printf("Shell in %s. Exit the shell to return to Quadstack.\n", container)
	session, err := podman.CreateExec(ctx, container, shellCommand, true)
	if err != nil {
		return err
	}
	stream, err := session.Start(ctx)
	if err != nil {
		return err
	}
	defer stream.Close()

	fd := int(os.Stdin.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return err
	}
	restored := false
	restore := func() {
		if !restored {
			term.Restore(fd, state)
			restored = true
		}
	}
	defer restore()

	resize := func() {
		if w, h, err := term.GetSize(fd); err == nil {
			session.Resize(ctx, uint16(w), uint16(h))
		}
	}
	resize()
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)
	go func() {
		for {
			select {
			case <-winch:
				resize()
			case <-ctx.Done():
				return
			}
		}
	}()

	// Keys go to the shell until a write fails because the shell is gone. That read takes one
	// more key from the terminal, so the user is asked for it below instead of losing it.
	input := make(chan struct{})
	go func() {
		io.Copy(stream, os.Stdin)
		close(input)
	}()
	_, copyErr := io.Copy(os.Stdout, stream)
	stream.Close()
	restore()
	code, err := session.ExitCode(ctx)
	switch {
	case err != nil:
		fmt.Printf("\nThe shell's exit code is unknown: %v\n", err)
	case copyErr != nil:
		fmt.Printf("\nThe connection to the shell ended: %v\n", copyErr)
	default:
		fmt.Printf("\nThe shell ended with exit code %d.\n", code)
	}
	fmt.Print("Press Enter to return to Quadstack.")
	<-input
	return nil
}
