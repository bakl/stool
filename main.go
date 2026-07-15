package main

import (
	"flag"
	"fmt"
	"os"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/bakl/stool/internal/cfgdir"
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
	flag.Parse()
	if *dirFlag != "" {
		if err := cfgdir.Set(*dirFlag); err != nil {
			fmt.Fprintln(os.Stderr, "stool: invalid -dir:", err)
			os.Exit(1)
		}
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
	if _, err := p.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "stool:", err)
		os.Exit(1)
	}

	// Push local changes when leaving, so the remotes always have the
	// latest: per-project repos first (their results land in data.json),
	// then the whole config.
	changed, notes := gitsync.SyncProjects(s)
	for _, n := range notes {
		fmt.Fprintln(os.Stderr, "stool: warning:", n)
	}
	if changed {
		_ = s.Save()
	}
	if note := gitsync.QuitSync(); note != "" {
		fmt.Println(note)
	}
}
