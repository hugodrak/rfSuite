package atc

import (
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestActivityLogPersistence(t *testing.T) {
	dir := t.TempDir()
	l := newActivityLog(dir)
	for i := range 520 {
		l.add(Entry{TStart: int64(1000 + i), TEnd: int64(2000 + i), DurS: 1, FreqHz: 121_500_000, Name: "GUARD", PeakDBFS: -40})
	}
	if got := l.recent(3); len(got) != 3 || got[0].TStart != 1519 || got[2].TStart != 1517 {
		t.Fatalf("recent newest first: %+v", got)
	}
	if n := len(l.recent(0)); n != logKeep {
		t.Fatalf("kept %d, want %d", n, logKeep)
	}
	// reload from disk
	l2 := newActivityLog(dir)
	got := l2.recent(1000)
	if len(got) != logKeep || got[0].TStart != 1519 || got[0].Recording != nil {
		t.Fatalf("reloaded %d entries, newest %+v", len(got), got[0])
	}
	b, _ := os.ReadFile(filepath.Join(dir, logFile))
	if len(b) == 0 {
		t.Fatal("no log file")
	}
}

func TestRecordingWAV(t *testing.T) {
	root := t.TempDir()
	tm := time.Date(2026, 12, 14, 10, 15, 30, 0, time.Local)
	r, err := startRecording(root, tm, "118.505", "ESSA TWR/../x")
	if err != nil {
		t.Fatal(err)
	}
	r.write(make([]float32, 16000))
	rel := r.finish(true)
	if rel != "20261214/101530_118505_ESSA_TWR_x.wav" {
		t.Fatalf("path %q", rel)
	}
	b, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil || len(b) != 44+32000 || string(b[:4]) != "RIFF" || binary.LittleEndian.Uint32(b[40:]) != 32000 ||
		binary.LittleEndian.Uint32(b[24:]) != 16000 {
		t.Fatalf("wav: %v len %d", err, len(b))
	}
	// discarded recordings are removed
	r2, _ := startRecording(root, tm, "118.505", "ESSA TWR")
	if p := r2.finish(false); p != "" {
		t.Fatalf("discarded path %q", p)
	}
	ents, _ := os.ReadDir(filepath.Join(root, "20261214"))
	if len(ents) != 1 {
		t.Fatalf("%d files", len(ents))
	}
}

func TestRecordingPathSafety(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "recordings", "atc")
	os.MkdirAll(filepath.Join(root, "20261214"), 0o755)
	os.WriteFile(filepath.Join(root, "20261214", "a.wav"), []byte("RIFFxxxx"), 0o644)
	os.WriteFile(filepath.Join(base, "secret.wav"), []byte("secret"), 0o644)
	os.WriteFile(filepath.Join(root, "20261214", "notes.txt"), []byte("x"), 0o644)
	// symlink escaping the root
	_ = os.Symlink(filepath.Join(base, "secret.wav"), filepath.Join(root, "20261214", "link.wav"))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /rec/{path...}", func(w http.ResponseWriter, r *http.Request) {
		serveRecording(w, r, root, r.PathValue("path"))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	for _, tc := range []struct {
		path string
		ok   bool
	}{
		{"20261214/a.wav", true},
		{"20261214/notes.txt", false},
		{"..%2F..%2Fsecret.wav", false},
		{"20261214/..%2F..%2F..%2Fsecret.wav", false},
		{"%2E%2E/%2E%2E/secret.wav", false},
		{"20261214%5C..%5C..%5Csecret.wav", false},
		{"20261214/link.wav", false},
		{"/etc/passwd.wav", false},
		{"20261214/.a.wav", false},
	} {
		resp, err := http.Get(srv.URL + "/rec/" + tc.path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if (resp.StatusCode == 200) != tc.ok {
			t.Errorf("%s: status %d, want ok=%v", tc.path, resp.StatusCode, tc.ok)
		}
	}
	for _, p := range []string{"../x.wav", "a/../b.wav", "/a.wav", "a//b.wav", "a\\b.wav", "", "a.WAV.txt"} {
		if validRecPath(p) {
			t.Errorf("validRecPath(%q) = true", p)
		}
	}
}
