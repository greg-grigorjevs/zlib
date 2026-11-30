package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/heartleo/zlib/internal/config"
	"github.com/heartleo/zlib/internal/zlib"
)

func TestSearchKindleConfirmation(t *testing.T) {
	m := resultsModel("books")
	m.cursor = 0
	m.books = []zlib.Book{{ID: "1", Hash: "abc", Name: "Book", Extension: "epub"}}
	if !strings.Contains(ansi.Strip(m.View().Content), "Ctrl+K Kindle") {
		t.Fatal("search results do not advertise Kindle delivery")
	}
	m = step(m, key("ctrl+k"))
	view := ansi.Strip(m.View().Content)
	if !strings.Contains(view, "Send to Kindle?") || !strings.Contains(view, "Send + download") || strings.Contains(view, "Cancel") || m.selectedID != "" {
		t.Fatal("Kindle shortcut must ask before downloading")
	}
	m = step(m, key("enter"))
	if m.selectedID != "1:abc" || !m.sendToKindle || !m.sendOnly {
		t.Fatal("default confirmation must send without keeping a download")
	}
	m.selectedID = ""
	m = step(m, key("ctrl+k"))
	m = step(m, key("esc"))
	m = step(m, key("enter"))
	if m.sendToKindle || m.sendOnly || !strings.Contains(ansi.Strip(m.View().Content), "Download book?") {
		t.Fatal("cancelled Kindle action leaked into a normal download")
	}
	m = step(m, key("esc"))
	m = step(m, key("ctrl+k"))
	m = step(m, key("right"))
	next, cmd := m.Update(key("enter"))
	m = next.(searchSelectModel)
	if m.selectedID != "1:abc" || !m.sendToKindle || m.sendOnly || cmd == nil {
		t.Fatal("confirmed Kindle action did not select the book for delivery")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("confirmed action did not leave the result selector")
	}
}

func TestSearchDownloadLoop(t *testing.T) {
	for _, mode := range []string{"send", "send-and-download", "flag", "download", "failure"} {
		t.Run(mode, func(t *testing.T) {
			selected := resultsModel("books")
			selected.opts = &zlib.SearchOptions{Extensions: []zlib.Extension{zlib.ExtEPUB}, Exact: true}
			selected.books = []zlib.Book{{ID: "1", Hash: "abc", Name: "Book"}}
			selected.page = 3
			selected.cursor = 0
			selected.listOffset = 0
			selected.selectedID = "1:abc"
			selected.sendToKindle = mode == "send" || mode == "send-and-download"
			selected.sendOnly = mode == "send"
			selected.confirmDownload = true
			downloads, returns := 0, 0
			failure := errors.New("fixture delivery failure")
			err := searchDownloadLoop(selected, func(m searchSelectModel) error {
				downloads++
				if m.selectedID != "1:abc" || m.sendOnly != selected.sendOnly {
					t.Fatal("download lost the selected action")
				}
				if mode == "failure" {
					return failure
				}
				return nil
			}, func(m searchSelectModel) (searchSelectModel, error) {
				returns++
				if m.selectedID != "" || m.sendToKindle || m.sendOnly || m.confirmDownload {
					t.Fatal("return to search retained the previous action")
				}
				if m.query != selected.query || m.page != selected.page || m.cursor != selected.cursor || len(m.books) != 1 {
					t.Fatal("return to search lost the results or position")
				}
				if m.state != searchStateFilter || m.filter.query != selected.query {
					t.Fatal("successful delivery must reopen the query form with the previous query")
				}
				if !m.filter.exact || len(m.filter.extensions) != 1 || m.filter.extensions[0] != zlib.ExtEPUB || !m.filter.editing {
					t.Fatal("query form must preserve filters and be ready to edit")
				}
				if returns == 1 {
					m.selectedID = "1:abc"
					m.sendToKindle = selected.sendToKindle
					m.sendOnly = selected.sendOnly
				}
				return m, nil
			}, mode == "flag")
			if mode == "failure" {
				if !errors.Is(err, failure) || returns != 0 {
					t.Fatal("delivery failure must be reported")
				}
			} else if err != nil {
				t.Fatal(err)
			} else if mode == "download" {
				if downloads != 1 || returns != 0 {
					t.Fatal("ordinary downloads must retain their exit behavior")
				}
			} else if downloads != 2 || returns != 2 {
				t.Fatal("Kindle delivery must allow another selection and exit when search is closed")
			}
		})
	}
}

func TestShellSearchKindleSendOnly(t *testing.T) {
	for _, outcome := range []string{"sent", "failed-download", "failed-smtp", "unsupported-early", "unsupported-downloaded"} {
		t.Run(outcome, func(t *testing.T) {
			isolateConfigHome(t)
			t.Setenv(kindleSMTPPasswordEnv, "fixture-password")
			if err := config.SaveKindleConfig(zlib.KindleConfig{To: "reader@kindle.com", From: "sender@example.com", SMTPHost: "smtp.example.com", SMTPPort: 587}); err != nil {
				t.Fatal(err)
			}
			m := newShellModel()
			var gotReq kindleBookRequest
			m.kindleBookDeliver = func(_ context.Context, req kindleBookRequest) (string, bool, error) {
				gotReq = req
				switch outcome {
				case "failed-download":
					return "Book", true, errors.New("GET https://signed.example/secret?token=1: connection reset")
				case "failed-smtp":
					return "book.epub", false, errors.New("fixture send failure")
				case "unsupported-downloaded":
					return "book.zip", true, errors.New("Kindle does not support this file type")
				default:
					path := filepath.Join(req.dir, "book.epub")
					if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
						return "", true, err
					}
					return filepath.Base(path), false, nil
				}
			}
			list := resultsModel("books")
			list.cursor = 0
			list.client = zlib.NewClient()
			ext := "epub"
			if outcome == "unsupported-early" {
				ext = "mobi"
			} else if outcome == "unsupported-downloaded" {
				ext = ""
			}
			list.books = []zlib.Book{{ID: "1", Hash: "abc", Name: "Book", Extension: ext}}
			m.open("list", list)
			m, _ = shellStep(m, key("ctrl+k"))
			m, cmd := shellStep(m, key("enter"))
			m, bgCmd := shellStep(m, cmd())
			if outcome == "unsupported-early" {
				if m.kind != "list" || len(m.kindleJobs) != 0 || bgCmd != nil {
					t.Fatalf("unsupported book started a background job: kind=%q jobs=%d", m.kind, len(m.kindleJobs))
				}
				if !strings.Contains(ansi.Strip(m.View().Content), "Kindle does not support") {
					t.Fatal("unsupported book did not show an error on the list")
				}
				return
			}
			if m.kind != "list" || len(m.kindleJobs) != 1 || bgCmd == nil {
				t.Fatalf("send-only did not stay on search results with a background job: kind=%q jobs=%d", m.kind, len(m.kindleJobs))
			}
			dir := m.kindleJobs[m.kindleJobID].dir
			if dir == "" {
				t.Fatal("send-only background job did not create a temporary directory")
			}
			t.Cleanup(func() { os.RemoveAll(dir) })
			if !strings.Contains(ansi.Strip(m.View().Content), "Sending to Kindle") {
				t.Fatal("background send has no progress indicator on the list")
			}
			msg := bgCmd()
			if !gotReq.sendOnly || gotReq.dir != dir || gotReq.id != "1:abc" {
				t.Fatalf("background request lost book or temp dir: %+v", gotReq)
			}
			m, _ = shellStep(m, msg)
			view := ansi.Strip(m.View().Content)
			switch outcome {
			case "sent":
				if !strings.Contains(view, "Email sent to Kindle: book.epub") {
					t.Fatalf("missing success notice: %s", view)
				}
			case "failed-download":
				if strings.Contains(view, "signed.example") || !strings.Contains(view, "[URL hidden]") || strings.Contains(view, "Check your Kindle inbox") {
					t.Fatalf("download failure leaked URL or showed SMTP inbox warning: %s", view)
				}
			case "failed-smtp":
				if !strings.Contains(view, "fixture send failure") || !strings.Contains(m.kindleFeedback, "Check your Kindle inbox") {
					t.Fatalf("SMTP failure missing error or inbox warning: view=%s feedback=%q", view, m.kindleFeedback)
				}
			case "unsupported-downloaded":
				if !strings.Contains(view, "Kindle does not support") {
					t.Fatalf("post-download unsupported file missing error: %s", view)
				}
			}
			if m.kind != "list" || m.page.(searchSelectModel).sendOnly || m.page.(searchSelectModel).sendToKindle {
				t.Fatal("send-only must stay on search without retaining the action")
			}
			if m.page.(searchSelectModel).state != searchStateResults {
				t.Fatal("background delivery must preserve the search results")
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatalf("temporary download directory was not removed: %v", err)
			}
		})
	}
}

func TestSearchKindleRequiresSelectableResult(t *testing.T) {
	for _, books := range [][]zlib.Book{nil, {{Name: "No download reference"}}} {
		m := newSearchSelectModel("books", nil, nil, false)
		m.state = searchStateResults
		m.books = books
		m = step(m, key("ctrl+k"))
		if m.confirmDownload || m.sendToKindle || m.selectedID != "" {
			t.Fatal("Kindle shortcut accepted an undownloadable result")
		}
	}
	m := newSearchSelectModel("books", nil, nil, false)
	m = step(m, key("ctrl+k"))
	if m.confirmDownload || m.sendToKindle {
		t.Fatal("Kindle shortcut was active while loading")
	}
}

func TestShellSearchKindleDownloadsThenSends(t *testing.T) {
	isolateConfigHome(t)
	t.Setenv(kindleSMTPPasswordEnv, "fixture-password")
	if err := config.SaveKindleConfig(zlib.KindleConfig{To: "reader@kindle.com", From: "sender@example.com", SMTPHost: "smtp.example.com", SMTPPort: 587}); err != nil {
		t.Fatal(err)
	}
	m := newShellModel()
	var gotReq kindleBookRequest
	m.kindleBookDeliver = func(_ context.Context, req kindleBookRequest) (string, bool, error) {
		gotReq = req
		path := filepath.Join(req.dir, "book.epub")
		if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
			return "", true, err
		}
		return filepath.Base(path), false, nil
	}
	list := newSearchSelectModel("books", zlib.NewClient(), nil, false)
	list.state = searchStateResults
	list.books = []zlib.Book{{ID: "1", Hash: "abc", Name: "Book", Extension: "epub"}}
	m.open("list", list)
	m, _ = shellStep(m, key("ctrl+k"))
	m, _ = shellStep(m, key("right"))
	m, cmd := shellStep(m, key("enter"))
	if cmd == nil {
		t.Fatal("confirmation did not finish the selector")
	}
	m, _ = shellStep(m, cmd())
	if m.kind != "directory" {
		t.Fatalf("expected directory selection, got %q", m.kind)
	}
	destDir := t.TempDir()
	directory := m.page.(downloadDirectoryModel)
	directory.accepted = true
	directory.dir = destDir
	m.page = directory
	bgCmd := m.completed()
	if m.kind != "list" || len(m.kindleJobs) != 1 || bgCmd == nil {
		t.Fatalf("expected immediate return to list with background Kindle job, got kind=%q jobs=%d", m.kind, len(m.kindleJobs))
	}
	if m.kindleJobs[m.kindleJobID].dir != "" {
		t.Fatal("Send + download must not mark the user directory as temporary")
	}
	m, _ = shellStep(m, bgCmd())
	if gotReq.sendOnly || gotReq.dir != destDir {
		t.Fatalf("Send + download lost target directory: %+v", gotReq)
	}
	if _, err := os.Stat(filepath.Join(destDir, "book.epub")); err != nil {
		t.Fatalf("Send + download did not keep the local file: %v", err)
	}
	if m.kind != "list" || !strings.Contains(ansi.Strip(m.View().Content), "Email sent to Kindle: book.epub") {
		t.Fatal("Send + download did not report completion on the book list")
	}
}
