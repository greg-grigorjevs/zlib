package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/heartleo/zlib/internal/config"
	zlib "github.com/heartleo/zlib/internal/zlib"
)

func (m *shellModel) openKindle(arg string) tea.Cmd {
	if arg == "config" {
		cfg, err := config.LoadKindleConfig()
		if err != nil && !os.IsNotExist(err) {
			m.setError(err.Error())
			return nil
		}
		if cfg.SMTPHost == "" {
			cfg.SMTPHost = defaultKindleSMTPHost
		}
		if cfg.SMTPPort == 0 {
			cfg.SMTPPort = defaultKindleSMTPPort
		}
		form := newInlineForm("Kindle settings", "Save", []formField{{label: "Kindle address", value: cfg.To}, {label: "From address", value: cfg.From}, {label: "SMTP host", value: cfg.SMTPHost}, {label: "SMTP port", value: strconv.Itoa(cfg.SMTPPort)}, {label: "SMTP security", value: cfg.SMTPSecurity, hint: "tls (SSL/TLS) or starttls; empty follows the port"}})
		form.validate = func(fields []formField) error {
			draft, err := shellKindleConfig(fields)
			if err != nil {
				return err
			}
			return draft.Validate()
		}
		return m.open("kindle-config", form)
	}
	if path, ok := strings.CutPrefix(arg, "send "); ok {
		path = strings.TrimSpace(path)
		if strings.HasPrefix(path, "\"") {
			if !strings.HasSuffix(path, "\"") || len(path) < 2 {
				m.setError("Close the quoted file path")
				return nil
			}
			path = path[1 : len(path)-1]
		}
		if path == "" {
			m.setError("Use /kindle send <file>")
			return nil
		}
		if info, err := os.Stat(path); err != nil || info.IsDir() {
			m.setError("File not found: " + path)
			return nil
		}
		m.kindlePath = path
		return m.open("kindle-confirm", shellConfirm{title: "Send to Kindle?", detail: filepath.Base(path), action: "Send"})
	}
	if arg != "" && arg != "send" {
		m.setError("Use /kindle send <file> or /kindle config")
		return nil
	}
	dir := filePickerStartDir()
	return m.open("kindle-file", newKindleFileModel(dir))
}
func shellKindleConfig(fields []formField) (zlib.KindleConfig, error) {
	port, err := strconv.Atoi(strings.TrimSpace(fields[3].value))
	if err != nil {
		return zlib.KindleConfig{}, fmt.Errorf("invalid SMTP port")
	}
	security := strings.ToLower(strings.TrimSpace(fields[4].value))
	return zlib.KindleConfig{To: fields[0].value, From: fields[1].value, SMTPHost: fields[2].value, SMTPPort: port, SMTPSecurity: security}, nil
}
func (m *shellModel) saveKindle(fields []formField) tea.Cmd {
	cfg, err := shellKindleConfig(fields)
	if err == nil {
		err = cfg.Validate()
	}
	if err == nil {
		err = config.SaveKindleConfig(cfg)
	}
	if err != nil {
		if form, ok := m.page.(inlineForm); ok {
			form.accepted = false
			form.message = "Could not save Kindle settings: " + err.Error()
			m.page = form
		}
	} else {
		m.openInfo("Kindle settings saved", "Saved to\n"+bookCell(config.KindleConfigPath()))
	}
	return nil
}
func (m *shellModel) sendKindle(path string) tea.Cmd {
	cfg, err := config.LoadKindleConfig()
	if err == nil {
		err = cfg.Validate()
	}
	if err != nil {
		if m.deliveryReturn != nil {
			return m.returnToDownloadCompletion(noticeInfo, "Set up Kindle in /config kindle")
		}
		m.commandErr = err
		m.openInfo("Kindle setup required", "Set up delivery with zlib kindle config or /kindle config.")
		return nil
	}
	password := os.Getenv(kindleSMTPPasswordEnv)
	if strings.TrimSpace(password) == "" {
		m.kindlePath = path
		form := newInlineForm("SMTP password", "Save and send", []formField{{
			label: "SMTP password", hint: "Saved to ~/.config/zlib/.env", secret: true,
		}})
		form.validate = func(fields []formField) error {
			_, err := validateSetting(kindleSMTPPasswordEnv, fields[0].value)
			return err
		}
		return m.open("kindle-password", form)
	}
	if !m.backgroundKindleEnabled() {
		return m.open("kindle-send", newKindleSendModel(path, cfg, password))
	}
	return m.startKindleBackground(path, cfg, password)
}

func isKindleSupportedExtension(ext string) bool {
	ext = strings.ToLower(strings.TrimSpace(ext))
	if ext == "" {
		return false
	}
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	return slices.Contains(kindleAllowedTypes, ext)
}

type kindleBookRequest struct {
	id       string
	bookName string
	ext      string
	client   *zlib.Client
	dir      string
	sendOnly bool
	noEmbed  bool
	cfg      zlib.KindleConfig
	password string
}

type kindleBackgroundJob struct {
	label  string
	path   string
	dir    string
	cancel context.CancelFunc
}

type kindleBackgroundDone struct {
	id      uint64
	label   string
	err     error
	preSMTP bool
}

type kindleOutcome struct {
	label   string
	err     error
	preSMTP bool
}

type kindleBackgroundNoticeExpired struct{ version uint64 }

func (m shellModel) backgroundKindleEnabled() bool {
	return !m.standalone || m.listSession
}

func (m shellModel) kindleSetupErrorMessage() string {
	if m.standalone {
		return "Set up Kindle with zlib kindle config"
	}
	return "Set up Kindle in /config kindle"
}

func (m *shellModel) prepareKindleBook(req kindleBookRequest) tea.Cmd {
	if req.ext != "" && !isKindleSupportedExtension(req.ext) {
		m.restore()
		m.setError("Kindle does not support this file type")
		return nil
	}
	cfg, err := config.LoadKindleConfig()
	if err == nil {
		err = cfg.Validate()
	}
	if err != nil {
		m.restore()
		m.setError(m.kindleSetupErrorMessage())
		return nil
	}
	req.cfg = cfg
	if !req.sendOnly && req.dir == "" {
		if m.listSession && m.fixedDir != "" {
			req.dir = m.fixedDir
		} else {
			m.pendingKindleBook = &req
			return m.chooseDirectory()
		}
	}
	return m.queueKindleBook(req)
}

func (m *shellModel) queueKindleBook(req kindleBookRequest) tea.Cmd {
	password := os.Getenv(kindleSMTPPasswordEnv)
	if strings.TrimSpace(password) == "" {
		m.pendingKindleBook = &req
		form := newInlineForm("SMTP password", "Save and send", []formField{{
			label: "SMTP password", hint: "Saved to ~/.config/zlib/.env", secret: true,
		}})
		form.validate = func(fields []formField) error {
			_, err := validateSetting(kindleSMTPPasswordEnv, fields[0].value)
			return err
		}
		return m.open("kindle-password", form)
	}
	req.password = password
	return m.startKindleBookBackground(req)
}

func (m *shellModel) startKindleBookBackground(req kindleBookRequest) tea.Cmd {
	var tempDir string
	if req.sendOnly {
		dir, err := os.MkdirTemp("", "zlib-kindle-*")
		if err != nil {
			m.restore()
			m.setError("Could not prepare Kindle delivery: " + err.Error())
			return nil
		}
		req.dir = dir
		tempDir = dir
	}
	if m.kindleJobs == nil {
		m.kindleJobs = make(map[uint64]kindleBackgroundJob)
	}
	m.kindleJobID++
	id := m.kindleJobID
	ctx, cancel := context.WithCancel(context.Background())
	label := strings.TrimSpace(req.bookName)
	if label == "" {
		label = req.id
	}
	m.kindleJobs[id] = kindleBackgroundJob{label: label, dir: tempDir, cancel: cancel}
	m.restore()
	m.kindleFeedback = ""
	deliver := m.kindleBookDeliver
	if deliver == nil {
		deliver = deliverBookToKindle
	}
	return func() tea.Msg {
		defer cancel()
		if tempDir != "" {
			defer os.RemoveAll(tempDir)
		}
		doneLabel, preSMTP, err := deliver(ctx, req)
		if doneLabel == "" {
			doneLabel = label
		}
		return kindleBackgroundDone{id: id, label: doneLabel, err: err, preSMTP: preSMTP}
	}
}

func deliverBookToKindle(ctx context.Context, req kindleBookRequest) (string, bool, error) {
	label := strings.TrimSpace(req.bookName)
	if label == "" {
		label = req.id
	}
	if req.client == nil {
		return label, true, fmt.Errorf("missing Z-Library client")
	}
	book, err := req.client.FetchBookContext(ctx, req.id)
	if err != nil {
		return label, true, fmt.Errorf("failed to fetch book: %w", err)
	}
	if book.Name != "" {
		label = book.Name
	}
	if book.DownloadURL == "" {
		return label, true, fmt.Errorf("no download URL available for book %s", req.id)
	}
	result, err := req.client.DownloadWithContext(ctx, book.DownloadURL, req.dir, nil)
	if err != nil {
		return label, true, err
	}
	label = filepath.Base(result.FilePath)
	if !req.noEmbed {
		_, _ = embedDownloadISBN(result.FilePath, book)
	}
	if !isKindleSupportedExtension(filepath.Ext(result.FilePath)) {
		return label, true, fmt.Errorf("Kindle does not support this file type")
	}
	if err := zlib.SendToKindleContext(ctx, result.FilePath, req.cfg, req.password); err != nil {
		return label, false, err
	}
	return label, false, nil
}

func (m *shellModel) startKindleBackground(path string, cfg zlib.KindleConfig, password string) tea.Cmd {
	if m.kindleJobs == nil {
		m.kindleJobs = make(map[uint64]kindleBackgroundJob)
	}
	m.kindleJobID++
	id := m.kindleJobID
	ctx, cancel := context.WithCancel(context.Background())
	job := kindleBackgroundJob{label: filepath.Base(path), path: path, cancel: cancel}
	if m.deliveryReturn != nil && m.deliveryReturn.sendOnly {
		job.dir = m.download.dir
		m.download.dir = ""
	}
	m.kindleJobs[id] = job
	var resume tea.Cmd
	if m.deliveryReturn != nil {
		resume = m.returnToDownloadCompletion(noticeInfo, "")
	} else {
		m.restore()
	}
	m.kindleFeedback = ""
	send := func() tea.Msg {
		defer cancel()
		if job.dir != "" {
			defer os.RemoveAll(job.dir)
		}
		return kindleBackgroundDone{id: id, err: zlib.SendToKindleContext(ctx, path, cfg, password)}
	}
	return tea.Batch(resume, send)
}

func (m *shellModel) cancelKindleJobs() {
	for id, job := range m.kindleJobs {
		job.cancel()
		if job.dir != "" {
			os.RemoveAll(job.dir)
		}
		delete(m.kindleJobs, id)
	}
}

func (m *shellModel) startKindleWait() tea.Cmd {
	if doctor, ok := m.page.(doctorPageModel); ok {
		doctor.stop()
	}
	m.generation++
	m.page = nil
	m.previous = nil
	m.kind = "kindle-wait"
	m.typing = false
	m.input.Blur()
	m.status = ""
	m.spinner = newLoadingSpinner()
	return m.spinner.Tick
}

func (m shellModel) pendingKindleLabels() []string {
	ids := make([]uint64, 0, len(m.kindleJobs))
	for id := range m.kindleJobs {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	labels := make([]string, 0, len(ids))
	for _, id := range ids {
		job := m.kindleJobs[id]
		label := job.label
		if label == "" {
			label = filepath.Base(job.path)
		}
		if label != "" {
			labels = append(labels, label)
		}
	}
	return labels
}

func (m shellModel) finishKindleBackground(done kindleBackgroundDone) (tea.Model, tea.Cmd) {
	job, ok := m.kindleJobs[done.id]
	if !ok {
		return m, nil
	}
	job.cancel()
	delete(m.kindleJobs, done.id)
	if job.dir != "" {
		os.RemoveAll(job.dir)
	}
	label := done.label
	if label == "" {
		label = job.label
	}
	if label == "" {
		label = filepath.Base(job.path)
	}
	m.kindleOutcomes = append(m.kindleOutcomes, kindleOutcome{label: label, err: done.err, preSMTP: done.preSMTP})
	m.kindleVersion++
	if m.kind != "info" {
		m.status = ""
	}
	m.kindleTone = noticeSuccess
	m.kindleFeedback = "Email sent to Kindle: " + label
	if done.err != nil {
		m.kindleTone = noticeError
		if done.preSMTP {
			m.kindleFeedback = "Kindle send failed: " + label + ": " + downloadFailureDetail(done.err)
		} else {
			m.kindleFeedback = "Kindle send failed: " + label + ": " + done.err.Error() + ". Check your Kindle inbox before resending."
		}
		if m.kind == "kindle-wait" && len(m.kindleJobs) == 0 {
			return m, tea.Quit
		}
		return m, nil
	}
	if m.kind == "kindle-wait" && len(m.kindleJobs) == 0 {
		return m, tea.Quit
	}
	version := m.kindleVersion
	return m, tea.Tick(shellNoticeTTL, func(time.Time) tea.Msg {
		return kindleBackgroundNoticeExpired{version: version}
	})
}

func saveKindleSMTPPassword(password string) error {
	store, err := newSettingsStore()
	if err != nil {
		return err
	}
	if err := store.save(kindleSMTPPasswordEnv, password); err != nil {
		return err
	}
	return os.Setenv(kindleSMTPPasswordEnv, password)
}
