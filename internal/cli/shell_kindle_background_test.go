package cli

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/heartleo/zlib/internal/config"
	zlib "github.com/heartleo/zlib/internal/zlib"
)

func TestKindleBackgroundCommandCancelsBlockedSMTP(t *testing.T) {
	isolateConfigHome(t)
	t.Setenv(kindleSMTPPasswordEnv, "fixture-password")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			accepted <- conn
		}
	}()
	cfg := zlib.KindleConfig{To: "reader@kindle.com", From: "sender@example.com", SMTPHost: "127.0.0.1", SMTPPort: listener.Addr().(*net.TCPAddr).Port}
	if err := config.SaveKindleConfig(cfg); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "book.epub")
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	m := newShellModel()
	m.download.sendOnly, m.download.dir = true, dir
	m.deliveryReturn = &downloadModel{sendOnly: true}
	cmd := m.sendKindle(path)
	result := make(chan tea.Msg, 1)
	go func() { result <- cmd() }()
	defer m.kindleJobs[1].cancel()
	select {
	case conn := <-accepted:
		defer conn.Close()
	case <-time.After(5 * time.Second):
		t.Fatal("send did not reach the local SMTP server")
	}
	m.openInfo("Other page", "Keep this content")
	if _, err := os.Stat(path); err != nil {
		t.Fatal("navigation removed the pending attachment")
	}
	m.kindleJobs[1].cancel()
	select {
	case msg := <-result:
		done := msg.(kindleBackgroundDone)
		if done.id != 1 || done.err == nil {
			t.Fatalf("canceled command returned %+v", done)
		}
		m, _ = shellStep(m, done)
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not interrupt the SMTP greeting")
	}
	if m.kind != "info" || m.status != "Keep this content" {
		t.Fatal("SMTP result changed the page")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("command did not clean its temporary download: %v", err)
	}
}

func TestKindleBackgroundSurvivesNavigation(t *testing.T) {
	isolateConfigHome(t)
	t.Setenv(kindleSMTPPasswordEnv, "fixture-password")
	if err := config.SaveKindleConfig(zlib.KindleConfig{To: "reader@kindle.com", From: "sender@example.com", SMTPHost: "smtp.example.com", SMTPPort: 587}); err != nil {
		t.Fatal(err)
	}
	m := newShellModel()
	if cmd := m.sendKindle("book.epub"); cmd == nil {
		t.Fatal("send did not schedule work")
	}
	if m.kind == "kindle-send" {
		t.Fatal("send blocks browsing on a sending page")
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "Sending to Kindle") {
		t.Fatal("background send has no progress feedback")
	}
	m.openInfo("Other page", "Keep this content")
	m, _ = shellStep(m, kindleBackgroundDone{id: 1})
	if m.kind != "info" || m.status != "Keep this content" || !strings.Contains(ansi.Strip(m.View().Content), "Email sent to Kindle") {
		t.Fatal("completion lost the current page or its feedback")
	}
	m, _ = shellStep(m, kindleBackgroundDone{id: 1, err: errors.New("late failure")})
	if strings.Contains(ansi.Strip(m.View().Content), "late failure") {
		t.Fatal("duplicate completion changed the result")
	}
	m.sendKindle("second.epub")
	m.sendKindle("third.epub")
	if len(m.kindleJobs) != 2 {
		t.Fatal("concurrent sends replaced each other")
	}
	m, _ = shellStep(m, kindleBackgroundDone{id: 3})
	version := m.kindleVersion
	m, _ = shellStep(m, kindleBackgroundDone{id: 2, err: errors.New("second failed")})
	m, _ = shellStep(m, kindleBackgroundNoticeExpired{version: version})
	if len(m.kindleJobs) != 0 || !strings.Contains(ansi.Strip(m.View().Content), "second failed") {
		t.Fatal("out-of-order completion or an old timer lost the failure")
	}
	for _, size := range [][2]int{{80, 24}, {40, 15}, {120, 30}} {
		m, _ = shellStep(m, tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		lines := strings.Split(m.View().Content, "\n")
		if len(lines) != size[1] {
			t.Fatalf("feedback changed the screen height at %v: %d rows", size, len(lines))
		}
		for _, line := range lines {
			if ansi.StringWidth(line) > size[0] {
				t.Fatalf("feedback overflows the screen at %v", size)
			}
		}
	}
	standalone := newShellModel()
	standalone.standalone = true
	standalone.sendKindle("book.epub")
	if standalone.kind != "kindle-send" || len(standalone.kindleJobs) != 0 {
		t.Fatal("standalone command stopped waiting for delivery")
	}
}

func TestKindleBackgroundOwnsTemporaryDownload(t *testing.T) {
	isolateConfigHome(t)
	t.Setenv(kindleSMTPPasswordEnv, "fixture-password")
	if err := config.SaveKindleConfig(zlib.KindleConfig{To: "reader@kindle.com", From: "sender@example.com", SMTPHost: "smtp.example.com", SMTPPort: 587}); err != nil {
		t.Fatal(err)
	}
	m := newShellModel()
	dir := t.TempDir()
	path := filepath.Join(dir, "book.epub")
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	m.download.sendOnly, m.download.dir = true, dir
	m.deliveryReturn = &downloadModel{sendOnly: true}
	m.sendKindle(path)
	m.restore()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("navigation removed an attachment still being sent: %v", err)
	}
	m, _ = shellStep(m, kindleBackgroundDone{id: 1, err: errors.New("fixture send failure")})
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("completed send left its temporary directory: %v", err)
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "fixture send failure") {
		t.Fatal("background failure was not reported")
	}
}

func TestCtrlKKindleConfigPasswordAndDetailsFlow(t *testing.T) {
	isolateConfigHome(t)
	t.Setenv(kindleSMTPPasswordEnv, "")
	m := newShellModel()
	list := resultsModel("books")
	list.cursor = 0
	list.client = zlib.NewClient()
	list.books = []zlib.Book{
		{ID: "1", Hash: "abc", Name: "Dune", Extension: "epub"},
		{ID: "2", Hash: "def", Name: "Foundation", Extension: "epub"},
	}
	m.open("list", list)

	// Missing Kindle config reports setup error without leaving the list.
	m, _ = shellStep(m, key("ctrl+k"))
	m, cmd := shellStep(m, key("enter"))
	m, _ = shellStep(m, cmd())
	if m.kind != "list" || len(m.kindleJobs) != 0 || !strings.Contains(ansi.Strip(m.View().Content), "Set up Kindle in /config kindle") {
		t.Fatalf("missing config did not report error on list: kind=%q jobs=%d view=%s", m.kind, len(m.kindleJobs), ansi.Strip(m.View().Content))
	}

	// Valid config with missing SMTP password opens the masked password form.
	if err := config.SaveKindleConfig(zlib.KindleConfig{To: "reader@kindle.com", From: "sender@example.com", SMTPHost: "smtp.example.com", SMTPPort: 587}); err != nil {
		t.Fatal(err)
	}
	m, _ = shellStep(m, key("ctrl+k"))
	m, cmd = shellStep(m, key("enter"))
	m, _ = shellStep(m, cmd())
	if m.kind != "kindle-password" || m.pendingKindleBook == nil {
		t.Fatalf("missing password did not open password form: kind=%q", m.kind)
	}
	// Cancelling password form restores the list without starting a job.
	m, cmd = shellStep(m, key("esc"))
	m, _ = shellStep(m, cmd())
	if m.kind != "list" || m.pendingKindleBook != nil || len(m.kindleJobs) != 0 {
		t.Fatal("password cancel did not restore list cleanly")
	}

	// Open book details (i), press Ctrl+K, save password, and immediately resume browsing.
	m.kindleBookDeliver = func(_ context.Context, req kindleBookRequest) (string, bool, error) {
		return req.bookName + ".epub", false, nil
	}
	m, _ = shellStep(m, key("i"))
	if !m.page.(searchSelectModel).detailOpen {
		t.Fatal("details did not open")
	}
	m, _ = shellStep(m, key("ctrl+k"))
	m, cmd = shellStep(m, key("enter"))
	m, _ = shellStep(m, cmd())
	if m.kind != "kindle-password" {
		t.Fatalf("details Ctrl+K did not open password form: kind=%q", m.kind)
	}
	form := m.page.(inlineForm)
	form.fields[0].value = "fixture-password"
	form.inputs[0].SetValue("fixture-password")
	m.page = form
	m, cmd = shellStep(m, key("ctrl+s"))
	m, bg1 := shellStep(m, cmd())
	if m.kind != "list" || len(m.kindleJobs) != 1 || bg1 == nil {
		t.Fatalf("saving password did not launch background job on list: kind=%q jobs=%d", m.kind, len(m.kindleJobs))
	}

	// Close details, scroll to second book, and send it concurrently while job 1 is still in flight.
	m, _ = shellStep(m, key("esc"))
	m, _ = shellStep(m, key("down"))
	if m.page.(searchSelectModel).cursor != 1 {
		t.Fatal("could not keep browsing while first Kindle send is running")
	}
	m, _ = shellStep(m, key("ctrl+k"))
	m, cmd = shellStep(m, key("enter"))
	m, bg2 := shellStep(m, cmd())
	if m.kind != "list" || len(m.kindleJobs) != 2 || bg2 == nil {
		t.Fatalf("second concurrent Ctrl+K send failed: kind=%q jobs=%d", m.kind, len(m.kindleJobs))
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "Sending to Kindle… (2)") {
		t.Fatalf("title row did not count both pending sends: %s", ansi.Strip(m.View().Content))
	}

	// Refine search with Ctrl+F while both sends are running; completion must not leave the filter form.
	m, _ = shellStep(m, key("ctrl+f"))
	if m.page.(searchSelectModel).state != searchStateFilter {
		t.Fatal("could not open search form while sends are running")
	}
	m, _ = shellStep(m, bg1())
	if m.kind != "list" || m.page.(searchSelectModel).state != searchStateFilter || len(m.kindleJobs) != 1 {
		t.Fatal("background completion interrupted the search form")
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "Email sent to Kindle: Dune.epub") {
		t.Fatalf("missing completion feedback on search form: %s", ansi.Strip(m.View().Content))
	}
	m, _ = shellStep(m, bg2())
	if len(m.kindleJobs) != 0 {
		t.Fatal("second job did not finish")
	}
}

func TestStandaloneSearchListSessionBackgroundKindleAndWaitOnExit(t *testing.T) {
	isolateConfigHome(t)
	t.Setenv(kindleSMTPPasswordEnv, "fixture-password")
	if err := config.SaveKindleConfig(zlib.KindleConfig{To: "reader@kindle.com", From: "sender@example.com", SMTPHost: "smtp.example.com", SMTPPort: 587}); err != nil {
		t.Fatal(err)
	}
	fixedDir := t.TempDir()
	list := resultsModel("books")
	list.cursor = 0
	list.client = zlib.NewClient()
	list.books = []zlib.Book{
		{ID: "1", Hash: "abc", Name: "Dune", Extension: "epub"},
		{ID: "2", Hash: "def", Name: "Foundation", Extension: "epub"},
	}
	m := newInteractiveListShell(list, listSessionOptions{
		client:   list.client,
		fixedDir: fixedDir,
	})
	var deliveredDir string
	m.kindleBookDeliver = func(_ context.Context, req kindleBookRequest) (string, bool, error) {
		deliveredDir = req.dir
		return req.bookName + ".epub", false, nil
	}
	if m.page.(searchSelectModel).inShell {
		t.Fatal("standalone search list must not render shell-only hints")
	}
	if strings.Contains(ansi.Strip(m.View().Content), "/ commands") {
		t.Fatal("standalone search list must not render shell footer")
	}

	// Ctrl+K -> Send + download with fixed --dir skips directory dialog and stays on list.
	m, _ = shellStep(m, key("ctrl+k"))
	m, _ = shellStep(m, key("right"))
	m, cmd := shellStep(m, key("enter"))
	m, bg1 := shellStep(m, cmd())
	if m.kind != "list" || len(m.kindleJobs) != 1 || bg1 == nil {
		t.Fatalf("standalone Send + download with --dir did not stay on list: kind=%q jobs=%d", m.kind, len(m.kindleJobs))
	}

	// Pressing q while a send is in flight enters kindle-wait instead of dropping the send.
	m, cmd = shellStep(m, key("q"))
	m, _ = shellStep(m, cmd())
	if m.kind != "kindle-wait" {
		t.Fatalf("quit with pending send opened %q, want kindle-wait", m.kind)
	}
	waitView := ansi.Strip(m.View().Content)
	if !strings.Contains(waitView, "Waiting for 1 Kindle send to finish") || !strings.Contains(waitView, "Dune") {
		t.Fatalf("kindle-wait view missing progress or title: %s", waitView)
	}

	// When the pending send completes, kindle-wait quits cleanly.
	m, quitCmd := shellStep(m, bg1())
	if deliveredDir != fixedDir {
		t.Fatalf("Send + download used dir %q, want %q", deliveredDir, fixedDir)
	}
	if quitCmd == nil {
		t.Fatal("finishing the last pending send did not exit kindle-wait")
	}
	if _, ok := quitCmd().(tea.QuitMsg); !ok {
		t.Fatal("finishing kindle-wait did not emit tea.QuitMsg")
	}
	if len(m.kindleOutcomes) != 1 || m.kindleOutcomes[0].err != nil {
		t.Fatalf("unexpected outcomes: %+v", m.kindleOutcomes)
	}

	// Ctrl+C during kindle-wait cancels pending jobs and cleans temp dirs.
	m2 := newInteractiveListShell(list, listSessionOptions{client: list.client})
	m2, _ = shellStep(m2, key("ctrl+k"))
	m2, cmd = shellStep(m2, key("enter"))
	m2, _ = shellStep(m2, cmd())
	tempDir := m2.kindleJobs[m2.kindleJobID].dir
	m2, cmd = shellStep(m2, key("q"))
	m2, _ = shellStep(m2, cmd())
	if m2.kind != "kindle-wait" {
		t.Fatalf("expected kindle-wait, got %q", m2.kind)
	}
	m2, quitCmd = shellStep(m2, key("ctrl+c"))
	if !m2.kindleCancelled || len(m2.kindleJobs) != 0 || quitCmd == nil {
		t.Fatal("Ctrl+C in kindle-wait did not cancel pending sends and quit")
	}
	if _, err := os.Stat(tempDir); !os.IsNotExist(err) {
		t.Fatalf("Ctrl+C in kindle-wait left temporary dir: %v", err)
	}
}
