# Desktop window

Start the daemon with `mobius outer`, then run `mobius-desktop`. The window reconnects automatically if the daemon is unavailable. Closing it leaves the daemon running.

Use `mobius-desktop --url http://127.0.0.1:7745` to choose a different HTTP loopback address. If the daemon requires a bearer token, set `MOBIUS_API_TOKEN` in the desktop process environment.

The [installer](../docs/runbooks/install.md) can install this window for you. To show a daemon on another machine, open an SSH tunnel as described there.

The desktop app is a separate Go module. On Linux install GTK 3 and WebKitGTK 4.1 development libraries, then build with:

```sh
go build -tags desktop,production,webkit2_41 -o mobius-desktop .
```

On macOS omit `webkit2_41` from the tags. Run `go test -race ./...` to test the proxy.
