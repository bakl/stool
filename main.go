package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"slices"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/bakl/stool/internal/cfgdir"
	"github.com/bakl/stool/internal/cli"
	"github.com/bakl/stool/internal/gitsync"
	"github.com/bakl/stool/internal/store"
	"github.com/bakl/stool/internal/tools"
	"github.com/bakl/stool/internal/ui"
)

func main() {
	// -dir (or STOOL_DIR) points stool at a different working directory —
	// config, projects, tools, vault and caches all live there.
	dirFlag := flag.String("dir", os.Getenv("STOOL_DIR"),
		"working directory for stool data (default ~/.config/stool; env STOOL_DIR)")
	// --json is accepted before the command too ("stool --json version").
	jsonFlag := flag.Bool("json", false, "machine-readable output for commands (see docs/cli.md)")
	flag.Usage = func() {
		fmt.Fprint(flag.CommandLine.Output(), cli.Usage())
		flag.PrintDefaults()
	}
	// Parse errors are handled below: with --json anywhere in argv the
	// caller (a GUI) must get a JSON envelope back, never a usage text.
	flag.CommandLine.Init(os.Args[0], flag.ContinueOnError)
	flag.CommandLine.SetOutput(io.Discard)
	if err := flag.CommandLine.Parse(os.Args[1:]); err != nil {
		if err == flag.ErrHelp {
			flag.CommandLine.SetOutput(os.Stderr)
			flag.Usage()
			os.Exit(0)
		}
		if slices.Contains(os.Args[1:], "--json") || slices.Contains(os.Args[1:], "-json") {
			os.Exit(cli.Run(os.Args[1:], os.Stdout, os.Stderr))
		}
		fmt.Fprintln(os.Stderr, "stool:", err)
		flag.CommandLine.SetOutput(os.Stderr)
		flag.Usage()
		os.Exit(2)
	}
	if *dirFlag != "" {
		if err := cfgdir.Set(*dirFlag); err != nil {
			fmt.Fprintln(os.Stderr, "stool: invalid -dir:", err)
			os.Exit(1)
		}
	}

	// A command runs once without the TUI (scripts, GUI front-ends). --json
	// alone never starts the TUI either: it gets a usage envelope.
	if flag.NArg() > 0 || *jsonFlag {
		args := flag.Args()
		if *jsonFlag {
			args = append(args, "--json")
		}
		os.Exit(cli.Run(args, os.Stdout, os.Stderr))
	}

	// No blocking sync here: the UI starts instantly on local data, and the
	// startup pull (global + per-project) runs in the BACKGROUND from the
	// model's Init, folding results into the live store when they arrive.
	s, err := store.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, "stool: failed to load data:", err)
		os.Exit(1)
	}

	// Materialize the bundled starter tools (never overwriting user edits).
	if err := tools.SeedBuiltins(); err != nil {
		fmt.Fprintln(os.Stderr, "stool: warning: could not seed built-in tools:", err)
	}

	p := tea.NewProgram(ui.NewModel(s))
	final, err := p.Run()
	if err != nil {
		fmt.Fprintln(os.Stderr, "stool:", err)
		os.Exit(1)
	}
	m := final.(ui.Model)
	// Fold in what other stool processes (the CLI) wrote since the last
	// refresh, so the final sync exports it and the save can't overwrite it.
	m.RefreshFromDisk()

	// Push local changes when leaving, so the remotes always have the
	// latest: per-project repos first (their results land in data.json),
	// then the whole config.
	changed, notes := gitsync.SyncProjects(s)
	for _, n := range notes {
		fmt.Fprintln(os.Stderr, "stool: warning:", n)
	}
	if changed {
		m.Save()
	}
	if note := gitsync.QuitSync(); note != "" {
		fmt.Println(note)
	}
}
