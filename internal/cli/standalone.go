package cli

import (
	"fmt"
	"os"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	zlib "github.com/heartleo/zlib/internal/zlib"
)

// Standalone commands share shell pages and transitions, then exit on return.
func newStandaloneShellCommand(command string) (shellModel, error) {
	m := newShellModel()
	m.standalone = true
	m.standaloneTitle = "Kindle"
	if strings.HasPrefix(command, "/weread") {
		m.standaloneTitle = "WeRead"
	}
	if strings.HasPrefix(command, "/meta") {
		m.standaloneTitle = "Metadata"
	}
	m.dispatch(command)
	if m.page == nil && m.kind == "" {
		return m, fmt.Errorf("%s", m.status)
	}
	return m, nil
}

func runStandaloneShellCommand(command string) error {
	if !isInteractive() {
		// Only the Kindle commands have a plain form to suggest.
		if strings.HasPrefix(command, "/kindle") {
			return fmt.Errorf("this command requires a terminal; use zlib kindle send <file> for non-interactive delivery")
		}
		return fmt.Errorf("this command requires a terminal")
	}
	m, err := newStandaloneShellCommand(command)
	if err != nil {
		return err
	}
	// The metadata page draws covers; the others have none to draw.
	var result tea.Model
	if strings.HasPrefix(command, "/meta") {
		result, err = runCoverProgram(m)
	} else {
		result, err = tea.NewProgram(m).Run()
	}
	if err != nil {
		return err
	}
	return result.(shellModel).commandErr
}

type listSessionOptions struct {
	client    *zlib.Client
	fullTitle bool
	fixedDir  string
	noEmbed   bool
}

func newInteractiveSearchShell(opts *zlib.SearchOptions, cfg listSessionOptions) shellModel {
	m := newShellModel()
	m.standalone = true
	m.listSession = true
	m.sessionClient = cfg.client
	m.sessionFullTitle = cfg.fullTitle
	m.fixedDir = cfg.fixedDir
	m.noEmbed = cfg.noEmbed
	m.open("search-form", newSearchFilterForm("", opts))
	return m
}

func newInteractiveListShell(list searchSelectModel, cfg listSessionOptions) shellModel {
	m := newShellModel()
	m.standalone = true
	m.listSession = true
	m.sessionClient = cfg.client
	m.sessionFullTitle = cfg.fullTitle
	m.fixedDir = cfg.fixedDir
	m.noEmbed = cfg.noEmbed
	m.open("list", list)
	return m
}

func runInteractiveSearchSession(opts *zlib.SearchOptions, cfg listSessionOptions) (searchSelectModel, error) {
	return runListShell(newInteractiveSearchShell(opts, cfg))
}

func runInteractiveListSession(list searchSelectModel, cfg listSessionOptions) (searchSelectModel, error) {
	return runListShell(newInteractiveListShell(list, cfg))
}

func runListShell(m shellModel) (searchSelectModel, error) {
	result, err := runCoverProgram(m)
	if err != nil {
		return searchSelectModel{}, err
	}
	final, ok := result.(shellModel)
	if !ok {
		return searchSelectModel{}, nil
	}
	final.cancelKindleJobs()
	final.cleanKindleDownload()
	var firstErr error
	for _, outcome := range final.kindleOutcomes {
		if outcome.err != nil {
			if firstErr == nil {
				firstErr = outcome.err
			}
			detail := outcome.err.Error()
			if outcome.preSMTP {
				detail = downloadFailureDetail(outcome.err)
			}
			lipgloss.Fprintf(os.Stderr, "%s Kindle send failed: %s: %s\n", colorRed(symbolError), safeText(outcome.label), safeText(detail))
			if !outcome.preSMTP {
				lipgloss.Fprintf(os.Stderr, "%s Check your Kindle inbox before resending.\n", colorFaint(symbolInfo))
			}
			continue
		}
		lipgloss.Fprintf(os.Stdout, "%s Email sent to Kindle: %s\n", colorGreen(symbolSuccess), safeText(outcome.label))
	}
	if final.kindleCancelled && firstErr == nil {
		firstErr = errCancelled
	}
	if final.selectedList != nil {
		selected := *final.selectedList
		if selected.err != nil {
			return selected, selected.err
		}
		return selected, nil
	}
	if page, ok := final.page.(searchSelectModel); ok && page.err != nil {
		return page, page.err
	}
	return searchSelectModel{}, firstErr
}
