package imap_test

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"go.laravel.com/eventtest"

	imap "github.com/orhan17/laravel-imap-go"
)

func paths(folders []*imap.Folder) []string {
	out := make([]string, len(folders))
	for i, f := range folders {
		out[i] = f.Path
	}

	return out
}

func TestFoldersListsEveryFolder(t *testing.T) {
	s := startServer(t)
	client := newApp(t, s)
	c := account(t, client)

	folders, err := c.Folders(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := paths(folders), []string{"Archive", "INBOX", "INBOX/Projects", "Trash"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Folders() = %v, want %v", got, want)
	}
	projects := folders[2]
	if projects.Name != "Projects" || projects.Delimiter != "/" || projects.Account != "default" || projects.Client() != c {
		t.Errorf("INBOX/Projects = %+v", projects)
	}
}

func TestFolderTreeNestsFolders(t *testing.T) {
	s := startServer(t)
	c := imap.NewClient(s.account())
	defer c.Disconnect()

	roots, err := c.FolderTree(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := paths(roots), []string{"Archive", "INBOX", "Trash"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("FolderTree() = %v, want %v", got, want)
	}
	inbox := roots[1]
	if !inbox.HasChildren() || len(inbox.Children) != 1 || inbox.Children[0].Path != "INBOX/Projects" {
		t.Errorf("INBOX's children = %v", paths(inbox.Children))
	}
	if roots[0].HasChildren() || roots[0].NoSelect() {
		t.Errorf("Archive = %+v, want no children", roots[0])
	}
}

func TestFolderFindsAFolderByPathOrName(t *testing.T) {
	s := startServer(t)
	c := imap.NewClient(s.account())
	defer c.Disconnect()

	for path, want := range map[string]string{"INBOX/Projects": "INBOX/Projects", "Projects": "INBOX/Projects", "inbox": "INBOX", "Trash": "Trash"} {
		f, err := c.Folder(t.Context(), path)
		if err != nil || f.Path != want {
			t.Errorf("Folder(%q) = %v, %v, want %s", path, f, err, want)
		}
	}
	for _, path := range []string{"Spam", "", "INBOX/*", "Proj*"} {
		if _, err := c.Folder(t.Context(), path); !errors.Is(err, imap.ErrFolderNotFound) {
			t.Errorf("Folder(%q) error = %v, want ErrFolderNotFound", path, err)
		}
	}
}

func TestCreatingRenamingAndDeletingFoldersDispatchesEvents(t *testing.T) {
	s := startServer(t)
	client := newApp(t, s)
	events := eventtest.New(client)
	c := account(t, client)
	ctx := client.Context()

	f, err := c.CreateFolder(ctx, "INBOX/Отчёты")
	if err != nil {
		t.Fatal(err)
	}
	if f.Path != "INBOX/Отчёты" || f.Name != "Отчёты" {
		t.Errorf("CreateFolder() = %+v", f)
	}
	events.AssertDispatched(func(e imap.FolderNew) bool { return e.Folder.Path == "INBOX/Отчёты" })

	// Select it, so renaming has to leave it first.
	if _, err := f.Query().Count(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.Rename(ctx, "Archive/2026"); err != nil {
		t.Fatal(err)
	}
	if f.Path != "Archive/2026" || f.Name != "2026" {
		t.Errorf("after Rename, the folder = %+v", f)
	}
	events.AssertDispatched(func(e imap.FolderMoved) bool {
		return e.Old.Path == "INBOX/Отчёты" && e.New.Path == "Archive/2026" && e.New.Name == "2026"
	})
	if _, err := c.Folder(ctx, "Archive/2026"); err != nil {
		t.Errorf("the renamed folder: %v", err)
	}

	if _, err := f.Query().Count(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteFolder(ctx, "Archive/2026"); err != nil {
		t.Fatal(err)
	}
	events.AssertDispatched(func(e imap.FolderDeleted) bool { return e.Folder.Path == "Archive/2026" })
	if _, err := c.Folder(ctx, "Archive/2026"); !errors.Is(err, imap.ErrFolderNotFound) {
		t.Errorf("the deleted folder: %v", err)
	}
	if err := c.DeleteFolder(ctx, "Archive/2026"); !errors.Is(err, imap.ErrFolderNotFound) {
		t.Errorf("deleting it again = %v", err)
	}

	if _, err := c.CreateFolder(ctx, ""); err == nil {
		t.Error("CreateFolder(\"\") succeeded")
	}
	if _, err := c.CreateFolder(ctx, "INBOX"); err == nil {
		t.Error("creating INBOX again succeeded")
	}
	if err := f.Rename(ctx, ""); err == nil {
		t.Error("Rename(\"\") succeeded")
	}
	if err := f.Rename(ctx, "Elsewhere"); err == nil {
		t.Error("renaming a deleted folder succeeded")
	}
	if err := f.Delete(ctx); err == nil {
		t.Error("deleting a deleted folder succeeded")
	}
	events.AssertDispatchedTimes[imap.FolderNew](1)
	events.AssertDispatchedTimes[imap.FolderMoved](1)
	events.AssertDispatchedTimes[imap.FolderDeleted](1)
}

func TestStatusCountsMessages(t *testing.T) {
	s := startServer(t)
	s.seed("INBOX", plain("a@example.com", "One", "1"), plain("b@example.com", "Two", "2"))
	s.seedAt("INBOX", plain("c@example.com", "Three", "3"), time.Now(), `\Seen`)
	c := imap.NewClient(s.account())
	defer c.Disconnect()

	inbox, err := c.Folder(t.Context(), "INBOX")
	if err != nil {
		t.Fatal(err)
	}
	status, err := inbox.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if status.Messages != 3 || status.Unseen != 2 || status.UIDNext != 4 || status.UIDValidity == 0 {
		t.Errorf("Status() = %+v", status)
	}

	missing := &imap.Folder{Path: "Nowhere"}
	*missing = *inbox
	missing.Path = "Nowhere"
	if _, err := missing.Status(t.Context()); !errors.Is(err, imap.ErrFolderNotFound) {
		t.Errorf("Status() of a missing folder = %v", err)
	}
}

func TestAppendStoresAMessage(t *testing.T) {
	s := startServer(t)
	c := imap.NewClient(s.account())
	defer c.Disconnect()
	sent, err := c.Folder(t.Context(), "Archive")
	if err != nil {
		t.Fatal(err)
	}

	date := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	uid, err := sent.Append(t.Context(), []byte(crlf(plain("taylor@example.com", "Sent copy", "Body."))), []string{"seen", "Flagged"}, date)
	if err != nil || uid != 1 {
		t.Fatalf("Append() = %d, %v", uid, err)
	}
	m, err := sent.Query().Find(t.Context(), uid)
	if err != nil {
		t.Fatal(err)
	}
	if m.Subject != "Sent copy" || !m.HasFlag(`\Seen`) || !m.HasFlag("flagged") || !m.InternalDate.Equal(date) {
		t.Errorf("the appended message = %q %v %v", m.Subject, m.Flags, m.InternalDate)
	}

	if _, err := sent.Append(t.Context(), nil, nil, time.Time{}); err == nil {
		t.Error("appending nothing succeeded")
	}
	gone := *sent
	gone.Path = "Gone"
	if _, err := gone.Append(t.Context(), []byte("Subject: x\r\n\r\nx"), nil, time.Time{}); err == nil {
		t.Error("appending to a missing folder succeeded")
	}
}

func TestSubscribeAndExpunge(t *testing.T) {
	s := startServer(t)
	uids := s.seed("INBOX", plain("a@example.com", "Keep", "1"), plain("b@example.com", "Drop", "2"))
	c := imap.NewClient(s.account())
	defer c.Disconnect()
	inbox, err := c.Folder(t.Context(), "INBOX")
	if err != nil {
		t.Fatal(err)
	}

	if err := inbox.Subscribe(t.Context()); err != nil {
		t.Errorf("Subscribe() = %v", err)
	}
	if err := inbox.Unsubscribe(t.Context()); err != nil {
		t.Errorf("Unsubscribe() = %v", err)
	}

	m, err := inbox.Messages().Find(t.Context(), uids[1])
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Delete(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if n, _ := inbox.Query().Count(t.Context()); n != 2 {
		t.Errorf("before Expunge, the folder has %d messages, want 2", n)
	}
	if err := inbox.Expunge(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := inbox.Query().Get(t.Context())
	if err != nil || !reflect.DeepEqual(subjects(got), []string{"Keep"}) {
		t.Errorf("after Expunge, the folder has %v, %v", subjects(got), err)
	}
}

func TestAFolderMadeAfterTheSelectedOneMovedIsSelectedAfresh(t *testing.T) {
	for _, rev1 := range []bool{false, true} {
		t.Run(map[bool]string{false: "IMAP4rev2", true: "IMAP4rev1"}[rev1], func(t *testing.T) {
			testSelectedFolderMoves(t, startServer(t, func(o *serverOptions) { o.rev1Only = rev1 }))
		})
	}
}

func testSelectedFolderMoves(t *testing.T, s *server) {
	s.seed("Archive", plain("a@example.com", "Old archive", "1"), plain("b@example.com", "Old archive 2", "2"))
	c := imap.NewClient(s.account())
	defer c.Disconnect()
	ctx := t.Context()

	archive, err := c.Folder(ctx, "Archive")
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := archive.Query().Count(ctx); n != 2 {
		t.Fatalf("Archive has %d messages", n)
	}
	if err := archive.Rename(ctx, "Archive 2025"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CreateFolder(ctx, "Archive"); err != nil {
		t.Fatal(err)
	}
	s.seed("Archive", plain("c@example.com", "New archive", "3"))
	got, err := c.Query("Archive").Get(ctx)
	if err != nil || !reflect.DeepEqual(subjects(got), []string{"New archive"}) {
		t.Errorf("after renaming the selected folder, the new Archive has %v, %v", subjects(got), err)
	}

	if err := c.DeleteFolder(ctx, "Archive"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.CreateFolder(ctx, "Archive"); err != nil {
		t.Fatal(err)
	}
	if n, err := c.Query("Archive").Count(ctx); err != nil || n != 0 {
		t.Errorf("after deleting the selected folder, the new Archive has %d messages, %v", n, err)
	}
}
