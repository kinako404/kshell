// Command kshell is a self-hosted web SSH client: terminals, files, system
// monitor, quick commands and port forwarding for any number of servers.
//
//	kshell [-addr 127.0.0.1:8096] [-data data]
//	kshell passwd          set the login password
//	kshell password-set    exit 0 when a login password is set, 1 when not
//	kshell version         print the version
package main

import "kshell/internal/app"

// version is set at release time with -ldflags "-X main.version=v0.1.0".
var version = "dev"

func main() {
	app.Main(version)
}
