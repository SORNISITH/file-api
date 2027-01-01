package fileapi

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

// Needs S3_TEST_ENDPOINT, S3_ACCESS_KEY and S3_SECRET_KEY of a MinIO for tests.
func TestS3List(t *testing.T) {
	store := S3FromEnv()
	if store.Endpoint = os.Getenv("S3_TEST_ENDPOINT"); store.Endpoint == "" {
		t.Skip("no S3_TEST_ENDPOINT")
	}
	store.Bucket = "test-list"
	if err := store.CreateBucket(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(t.Context(), "outside", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	store.Folder = "my backups"
	want := []string{"files/a?b#c%20.enc", "files/សួស្តី.enc"}
	for n := range 1001 { // more than one page
		want = append(want, fmt.Sprintf("app-%04d.enc", n))
	}
	for _, name := range want {
		if err := store.Save(t.Context(), name, strings.NewReader("x")); err != nil {
			t.Fatal(name, err)
		}
	}
	list := func() (got []string) {
		if err := store.List(t.Context(), func(id string) error { got = append(got, id); return nil }); err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := list()
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatal(len(got), got[:min(5, len(got))])
	}
	for _, name := range want {
		if err := store.Delete(t.Context(), name); err != nil {
			t.Fatal(name, err)
		}
	}
	if left := list(); len(left) != 0 {
		t.Error(left)
	}
}
