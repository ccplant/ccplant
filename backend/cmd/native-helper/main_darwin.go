// Build separately with CGO_ENABLED=0. Never install setuid.
package main

import (
	"flag"
	"log"
	"os"

	"github.com/takutakahashi/agentapi-proxy/pkg/nativeisolation"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "stage" {
		if err := nativeisolation.Stage(os.Args[2:]); err != nil {
			_, _ = os.NewFile(5, "stage").WriteString(err.Error())
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "reap" {
		if err := nativeisolation.Reap(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	var p nativeisolation.Policy
	flag.StringVar(&p.Directory, "directory", "", "root-owned runtime directory")
	flag.StringVar(&p.Binary, "binary", "", "root-owned ccplant executable")
	flag.StringVar(&p.Tools, "tools", "", "public read-only tools tree")
	flag.IntVar(&p.Manager, "manager-uid", 0, "authorized unprivileged manager UID")
	flag.IntVar(&p.FirstUID, "first-uid", 0, "first reserved unmapped UID/GID")
	flag.IntVar(&p.Slots, "slots", 0, "number of consecutive reserved identities")
	flag.Parse()
	if err := p.Serve(); err != nil {
		log.Fatal(err)
	}
}
