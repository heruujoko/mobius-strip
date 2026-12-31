package board

import (
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"runtime"
	"syscall"
)

// sourceURL accepts only absolute web addresses.
func sourceURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", errors.New("this card has no http or https address")
	}
	return u.String(), nil
}

// openURL shows an address in the browser. It returns when the opener does.
func openURL(address string) error {
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	cmd := exec.Command(name, address)
	// Its own session keeps the opener away from our terminal, and keeps the
	// browser running after the board closes.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s failed (%w); copy the address from the details", name, err)
	}
	return nil
}
