package cli

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	zlib "github.com/heartleo/zlib/internal/zlib"
)

func TestInteractiveSearchUsesFiftyBooksPerPage(t *testing.T) {
	request := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/eapi/book/search" || r.ParseForm() != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		request <- r.Form.Get("page") + ":" + r.Form.Get("limit")
		fmt.Fprint(w, `{"success":1,"books":[],"pagination":{"current":2,"total_pages":3}}`)
	}))
	defer server.Close()
	client := zlib.NewClient(zlib.WithDomain(server.URL))
	client.SetCookies(map[string]string{"remix_userid": "1", "remix_userkey": "fixture"})
	m := newSearchSelectModel("books", client, nil, false)
	if _, ok := m.fetchPage(2)().(searchResultMsg); !ok {
		t.Fatal("interactive search did not return an EAPI result")
	}
	if got := <-request; got != "2:50" {
		t.Fatalf("interactive search requested page:limit %q, want 2:50", got)
	}
}

func TestSearchBySelectedAuthor(t *testing.T) {
	request := make(chan map[string]string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/eapi/book/search" || r.ParseForm() != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		values := make(map[string]string)
		for _, key := range []string{"message", "order", "page", "limit", "yearFrom", "yearTo", "languages[]", "extensions[]", "e"} {
			values[key] = r.Form.Get(key)
		}
		request <- values
		fmt.Fprint(w, `{"success":1,"books":[{"id":42,"title":"Newest","author":"A Writer","year":2024},{"id":43,"title":"Older","author":"A Writer","year":2005}],"pagination":{"current":1,"total_pages":2}}`)
	}))
	defer server.Close()
	client := zlib.NewClient(zlib.WithDomain(server.URL))
	client.SetCookies(map[string]string{"remix_userid": "1", "remix_userkey": "fixture"})
	opts := &zlib.SearchOptions{
		Exact: true, FromYear: 2000, ToYear: 2025,
		Languages: []zlib.Language{zlib.LangEnglish}, Extensions: []zlib.Extension{zlib.ExtEPUB}, Order: zlib.OrderTitleAZ,
	}
	m := resultsModel("old query")
	m.client, m.opts = client, opts
	m.books = []zlib.Book{{Authors: []string{"Other Author"}}, {Authors: []string{" A Writer ", "Coauthor"}}}
	m.listOffset = 1
	m.reducedMotion = true
	if !strings.Contains(ansi.Strip(m.View().Content), "a author") {
		t.Fatal("missing author shortcut hint")
	}
	next, cmd := m.Update(key("a"))
	m = next.(searchSelectModel)
	if cmd == nil || m.state != searchStateLoading || m.page != 1 || m.loadingPage != 1 || m.totalPages != 0 || m.cursor != 0 || m.listOffset != 0 {
		t.Fatalf("author search did not restart on page one: %+v", m)
	}
	if opts.Order != zlib.OrderTitleAZ {
		t.Fatal("author shortcut mutated the original search options")
	}
	message := cmd()
	if _, ok := message.(searchResultMsg); !ok {
		t.Fatalf("author search failed: %+v", message)
	}
	got := <-request
	for key, want := range map[string]string{
		"message": "author:A Writer", "order": "year", "page": "1", "limit": "50",
		"yearFrom": "2000", "yearTo": "2025", "languages[]": "english", "extensions[]": "epub", "e": "1",
	} {
		if got[key] != want {
			t.Errorf("request %s = %q, want %q", key, got[key], want)
		}
	}
	next, _ = m.Update(message)
	m = next.(searchSelectModel)
	if m.state != searchStateResults || len(m.books) != 2 || m.books[0].Year != "2024" || m.books[1].Year != "2005" {
		t.Fatalf("author results not displayed in server order: %+v", m.books)
	}
	view := ansi.Strip(m.View().Content)
	if !strings.Contains(view, "Search: author:A Writer") {
		t.Fatalf("author query not visible: %q", view)
	}
	m = step(m, key("/"))
	if m.filter.query != "author:A Writer" || m.filter.order != zlib.OrderYear {
		t.Fatal("refining author search lost query or year sort")
	}
}

func TestAuthorShortcutWithoutOptions(t *testing.T) {
	m := resultsModel("old query")
	m.books[m.cursor].Authors = []string{"A Writer"}
	m = step(m, key("a"))
	if m.query != "author:A Writer" || m.opts == nil || m.opts.Order != zlib.OrderYear || m.state != searchStateLoading {
		t.Fatal("author shortcut needs to work without existing search options")
	}
}

func TestAuthorShortcutUnavailable(t *testing.T) {
	for _, scenario := range []string{"empty", "no author", "blank author", "feed", "favorites", "loading", "error"} {
		t.Run(scenario, func(t *testing.T) {
			m := resultsModel("original")
			m.books[m.cursor].Authors = []string{"A Writer"}
			switch scenario {
			case "empty":
				m.books = nil
			case "no author":
				m.books[m.cursor].Authors = nil
			case "blank author":
				m.books[m.cursor].Authors = []string{"  "}
			case "feed":
				m.feed = func() ([]zlib.Book, error) { return nil, nil }
			case "favorites":
				m.feedPage = func(int) (zlib.SearchResult, error) { return zlib.SearchResult{}, nil }
			case "loading":
				m.state = searchStateLoading
			case "error":
				m.err = fmt.Errorf("search failed")
			}
			state := m.state
			next, cmd := m.Update(key("a"))
			m = next.(searchSelectModel)
			if m.query != "original" || m.state != state || cmd != nil {
				t.Fatalf("unavailable author shortcut changed search: %+v", m)
			}
		})
	}
}

func TestSearchViewportAndInlineEditor(t *testing.T) {
	for _, width := range []int{30, 40, 80, 120} {
		m := resultsModel("中文 search")
		m.books = nil
		for i := range 50 {
			m.books = append(m.books, zlib.Book{ID: fmt.Sprint(i + 1), Hash: "abcdef", Name: "中文书名 with a long English title", Authors: []string{"Author"}})
		}
		next, _ := m.Update(tea.WindowSizeMsg{Width: width, Height: 24})
		m = next.(searchSelectModel)
		m = step(m, tea.KeyPressMsg{Code: tea.KeyEnd})
		if m.cursor != 49 || !strings.Contains(ansi.Strip(m.View().Content), "> 50") {
			t.Fatal("last search result is not visible")
		}
		for _, editing := range []bool{false, true} {
			if editing {
				m = step(m, key("/"))
			}
			view := m.View()
			if !view.AltScreen {
				t.Fatal("search needs alternate screen")
			}
			lines := strings.Split(view.Content, "\n")
			if len(lines) > 24 {
				t.Fatal("search exceeds terminal height")
			}
			for _, line := range lines {
				if ansi.StringWidth(line) > width {
					t.Fatalf("line exceeds %d: %q", width, line)
				}
			}
			if editing && !strings.Contains(ansi.Strip(view.Content), "search") {
				t.Fatalf("missing editor help: %q", ansi.Strip(view.Content))
			}
		}
	}
}

func TestCtrlFReopensDirectSearch(t *testing.T) {
	for _, state := range []string{"results", "empty", "error"} {
		t.Run(state, func(t *testing.T) {
			m := resultsModel("golang")
			switch state {
			case "empty":
				m.books = nil
			case "error":
				m.err = fmt.Errorf("search failed")
			}
			m = step(m, tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl})
			if m.state != searchStateFilter || m.filter.input.Value() != "golang" {
				t.Fatal("Ctrl+F did not reopen the current query")
			}
			m.filter.input.SetValue("new query")
			m = step(m, tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
			if m.query != "new query" || m.state != searchStateLoading {
				t.Fatal("refined search was not submitted")
			}
		})
	}
}

func TestEmptySearchCanEditQuery(t *testing.T) {
	m := resultsModel("no results")
	m.books = nil
	m = step(m, key("/"))
	if !strings.Contains(ansi.Strip(m.View().Content), "search") {
		t.Fatalf("empty editor has no submit hint: %q", ansi.Strip(m.View().Content))
	}
	m.filter.input.SetValue("new query")
	m = step(m, tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	if m.query != "new query" || m.state != searchStateLoading {
		t.Fatal("empty search cannot be retried")
	}
}

func TestBookFeedModelHasNoSearchOrPagination(t *testing.T) {
	m := newBookFeedSelectModel("Recommended books", func() ([]zlib.Book, error) {
		return []zlib.Book{{ID: "42", Hash: "abc", Name: "A Book"}}, nil
	})
	message := m.fetchPage(1)()
	result, ok := message.(searchResultMsg)
	if !ok || len(result.books) != 1 || result.books[0].ID != "42" {
		t.Fatalf("feed message = %+v", message)
	}
	m.state = searchStateResults
	m.books = result.books
	m.totalPages = 1
	m = step(m, key("/"))
	if m.state != searchStateResults {
		t.Fatalf("slash changed feed state to %v", m.state)
	}
	m = step(m, key("l"))
	if m.state != searchStateResults {
		t.Fatalf("right changed feed state to %v", m.state)
	}
	view := m.View().Content
	if !strings.Contains(view, "Recommended books") || strings.Contains(view, "page") || strings.Contains(view, " search") {
		t.Fatalf("unexpected feed view: %q", view)
	}
	m = step(m, key("enter"))
	m = step(m, tea.KeyPressMsg{Code: tea.KeyRight})
	m = step(m, key("enter"))
	if m.selectedID != "42:abc" {
		t.Fatalf("selectedID = %q", m.selectedID)
	}
}

func TestSavedBooksModelPagesWithoutSearch(t *testing.T) {
	m := newSavedBooksSelectModel(func(page int) (zlib.SearchResult, error) {
		return zlib.SearchResult{Books: []zlib.Book{{ID: "42", Hash: "abc", Name: "Saved"}}, Page: page, TotalPages: 3}, nil
	})
	m.state = searchStateResults
	m.page = 1
	m.totalPages = 3
	m.books = []zlib.Book{{ID: "42", Hash: "abc", Name: "Saved"}}
	m = step(m, key("/"))
	if m.state != searchStateResults {
		t.Fatalf("slash changed saved state to %v", m.state)
	}
	m = step(m, key("l"))
	if m.state != searchStateLoading {
		t.Fatalf("right did not load the next page: %v", m.state)
	}
	if !strings.Contains(m.View().Content, "Favorites") {
		t.Fatal("saved title missing")
	}
}

func resultsModel(query string) searchSelectModel {
	m := newSearchSelectModel(query, nil, nil, false)
	m.state = searchStateResults
	m.books = []zlib.Book{{Name: "A"}, {Name: "B"}}
	m.totalPages = 3
	m.page = 2
	m.cursor = 1
	return m
}

func key(s string) tea.KeyPressMsg {
	switch s {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "ctrl+c":
		return tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	default:
		return tea.KeyPressMsg{Code: []rune(s)[0], Text: s}
	}
}

func step(m searchSelectModel, k tea.KeyPressMsg) searchSelectModel {
	next, _ := m.Update(k)
	return next.(searchSelectModel)
}

func TestSlashEntersFilterPrefilled(t *testing.T) {
	m := step(resultsModel("golang"), key("/"))
	if m.state != searchStateFilter {
		t.Fatalf("state = %v, want filter", m.state)
	}
	if m.filter.input.Value() != "golang" {
		t.Errorf("input = %q, want prefilled %q", m.filter.input.Value(), "golang")
	}
}

func TestFilterEnterRerunsWithNewQuery(t *testing.T) {
	m := step(resultsModel("golang"), key("/"))
	m.filter.input.SetValue("rust")
	m = step(m, tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	if m.state != searchStateLoading {
		t.Fatalf("state = %v, want loading", m.state)
	}
	if m.query != "rust" {
		t.Errorf("query = %q, want rust", m.query)
	}
	if m.page != 1 {
		t.Errorf("page = %d, want reset to 1", m.page)
	}
	if m.totalPages != 0 {
		t.Errorf("totalPages = %d, want reset to 0 while loading", m.totalPages)
	}
	if m.cursor != 0 {
		t.Errorf("cursor = %d, want reset to 0", m.cursor)
	}
}

func TestFilterEnterPreservesNonEmptyWhitespace(t *testing.T) {
	m := step(resultsModel("golang"), key("/"))
	m.filter.input.SetValue(" golang ")
	m = step(m, tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	if m.state != searchStateLoading {
		t.Fatalf("state = %v, want loading", m.state)
	}
	if m.query != " golang " {
		t.Errorf("query = %q, want whitespace preserved", m.query)
	}
}

func TestFilterEnterUnchangedQueryReturnsToResults(t *testing.T) {
	m := step(resultsModel("golang"), key("/"))
	m = step(m, tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	if m.state != searchStateLoading {
		t.Fatalf("state = %v, want loading", m.state)
	}
	if m.query != "golang" {
		t.Errorf("query = %q, want unchanged golang", m.query)
	}
}

func TestFilterEscCancels(t *testing.T) {
	m := step(resultsModel("golang"), key("/"))
	m.filter.input.SetValue("rust")
	m = step(m, key("esc"))
	if m.state != searchStateResults {
		t.Fatalf("state = %v, want results", m.state)
	}
	if m.query != "golang" {
		t.Errorf("query = %q, want unchanged golang after cancel", m.query)
	}
}

func TestFilterCtrlCQuits(t *testing.T) {
	m := step(resultsModel("golang"), key("/"))
	m = step(m, key("ctrl+c"))
	if !m.quitting {
		t.Errorf("ctrl+c while filtering should quit")
	}
	if m.state != searchStateFilter {
		t.Errorf("state = %v, want still filter while quitting", m.state)
	}
}

func TestFilterTypingDoesNotQuitOnQ(t *testing.T) {
	m := step(resultsModel("golang"), key("/"))
	m.filter.input.SetValue("")
	m = step(m, key("q")) // must be treated as text, not quit
	if m.quitting {
		t.Errorf("typing 'q' while filtering should not quit")
	}
	if m.state != searchStateFilter {
		t.Errorf("state = %v, want still filter", m.state)
	}
}
