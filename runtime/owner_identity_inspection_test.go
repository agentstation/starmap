package runtime

import (
	"crypto/sha256"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

type inspectedEntry struct {
	size    int64
	mode    fs.FileMode
	modTime time.Time
	content [sha256.Size]byte
}

// snapshotRuntimeTree records each entry so a test can prove that inspection wrote nothing.
// It reads each entry with os.Lstat, not fs.DirEntry.Info: on Windows the directory
// listing returns the metadata that NTFS keeps in the parent index, and NTFS can
// refresh that copy when another call opens the file. A regular file also records
// its content digest.
func snapshotRuntimeTree(t *testing.T, directory string) map[string]inspectedEntry {
	t.Helper()
	tree := make(map[string]inspectedEntry)
	err := filepath.WalkDir(directory, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		entry := inspectedEntry{size: info.Size(), mode: info.Mode(), modTime: info.ModTime()}
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			entry.content = sha256.Sum256(data)
		}
		tree[path] = entry
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// wantRuntimeTreeUnchanged fails with each entry that differs from the snapshot.
func wantRuntimeTreeUnchanged(t *testing.T, directory string, before map[string]inspectedEntry) {
	t.Helper()
	after := snapshotRuntimeTree(t, directory)
	if maps.Equal(before, after) {
		return
	}
	for _, path := range slices.Sorted(maps.Keys(maps.Collect(func(yield func(string, struct{}) bool) {
		for path := range before {
			if !yield(path, struct{}{}) {
				return
			}
		}
		for path := range after {
			if !yield(path, struct{}{}) {
				return
			}
		}
	}))) {
		old, hadOld := before[path]
		current, hasCurrent := after[path]
		if hadOld != hasCurrent || old != current {
			t.Errorf("%s: before %+v (present %t), after %+v (present %t)", path, old, hadOld, current, hasCurrent)
		}
	}
	t.Fatal("inspection changed the runtime directory")
}

func wantRetainedIdentity(t *testing.T, got RetainedSchedulerIdentity, err error, want RetainedSchedulerIdentity) {
	t.Helper()
	if !ownerRecordInspectionSupported {
		want = RetainedSchedulerIdentity{Status: OwnerRecordUnverified}
	}
	if err != nil || got != want {
		t.Fatalf("retained identity = %+v, %v; want %+v", got, err, want)
	}
}

func TestRetainedSchedulerIdentityMatchesActiveRuntime(t *testing.T) {
	t.Parallel()
	owner := DirectoryOwner{Product: "starmap", Deployment: "local", Instance: "default"}
	for _, test := range []struct {
		name       string
		configured string
		origin     SchedulerIdentityOrigin
	}{
		{"instance seed", "", SchedulerIdentityInstanceSeed},
		{"configured", " replica-a ", SchedulerIdentityConfigured},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			directory := privateRuntimeDirectory(t)
			connected := openTestRuntime(t, WithStateDirectory(directory), WithSchedulerIdentity(test.configured))
			before := snapshotRuntimeTree(t, directory)
			got, err := InspectRetainedSchedulerIdentity(t.Context(), directory, owner, test.configured)
			wantRetainedIdentity(t, got, err, RetainedSchedulerIdentity{
				Status: OwnerRecordMatches, Identity: connected.Status().InstanceIdentity, Origin: test.origin,
			})
			if after := snapshotRuntimeTree(t, directory); !maps.Equal(before, after) {
				t.Fatalf("inspection changed the runtime directory:\nbefore %v\nafter  %v", before, after)
			}
			other, err := Open(t.Context(), WithStateDirectory(directory), WithCatalogSource("embedded"), WithAcquisitionEnabled(false))
			if other != nil {
				_ = other.Close()
			}
			if err == nil {
				t.Fatal("inspection released the active runtime lock")
			}
			if err := connected.Close(); err != nil {
				t.Fatal(err)
			}
			got, err = InspectRetainedSchedulerIdentity(t.Context(), directory, owner, test.configured)
			wantRetainedIdentity(t, got, err, RetainedSchedulerIdentity{
				Status: OwnerRecordMatches, Identity: connected.Status().InstanceIdentity, Origin: test.origin,
			})
		})
	}
}

func TestRetainedSchedulerIdentityRefusesAnotherBinding(t *testing.T) {
	t.Parallel()
	owner := DirectoryOwner{Product: "starmap", Deployment: "local", Instance: "default"}
	seeded := privateRuntimeDirectory(t)
	if err := openTestRuntime(t, WithStateDirectory(seeded)).Close(); err != nil {
		t.Fatal(err)
	}
	configured := privateRuntimeDirectory(t)
	if err := openTestRuntime(t, WithStateDirectory(configured), WithSchedulerIdentity("replica-a")).Close(); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name       string
		directory  string
		owner      DirectoryOwner
		configured string
	}{
		{"override on a seeded record", seeded, owner, "replica-a"},
		{"no override on a configured record", configured, owner, ""},
		{"another override", configured, owner, "replica-b"},
		{"another instance", seeded, DirectoryOwner{Product: "starmap", Deployment: "local", Instance: "other"}, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := InspectRetainedSchedulerIdentity(t.Context(), test.directory, test.owner, test.configured)
			wantRetainedIdentity(t, got, err, RetainedSchedulerIdentity{Status: OwnerRecordConflict})
		})
	}
}

func TestRetainedSchedulerIdentityAbsentWithoutWrites(t *testing.T) {
	t.Parallel()
	owner := DirectoryOwner{Product: "starport", Deployment: "local", Instance: "default"}
	missing := filepath.Join(t.TempDir(), "absent")
	got, err := InspectRetainedSchedulerIdentity(t.Context(), missing, owner, "")
	wantRetainedIdentity(t, got, err, RetainedSchedulerIdentity{Status: OwnerRecordAbsent})
	if _, err := os.Lstat(missing); !os.IsNotExist(err) {
		t.Fatal("inspection created the missing directory")
	}
	record, err := encodeOwnerRecord(owner, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name  string
		files map[string][]byte
	}{
		{"empty directory", nil},
		{"owner record without a seed", map[string][]byte{ownerRecordName: record}},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			for name, data := range test.files {
				if err := os.WriteFile(filepath.Join(directory, name), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			before := snapshotRuntimeTree(t, directory)
			got, err := InspectRetainedSchedulerIdentity(t.Context(), directory, owner, "")
			wantRetainedIdentity(t, got, err, RetainedSchedulerIdentity{Status: OwnerRecordAbsent})
			wantRuntimeTreeUnchanged(t, directory, before)
		})
	}
}

func TestRetainedSchedulerIdentityRefusesInvalidSeedState(t *testing.T) {
	t.Parallel()
	owner := DirectoryOwner{Product: "starport", Deployment: "local", Instance: "default"}
	record, err := encodeOwnerRecord(owner, "")
	if err != nil {
		t.Fatal(err)
	}
	validSeed := []byte("00112233445566778899aabbccddeeff")
	for _, test := range []struct {
		name  string
		files map[string][]byte
		dirs  []string
		link  bool
	}{
		{"layer state without a seed", nil, []string{layerDirectoryName}, false},
		{"legacy seed", map[string][]byte{filepath.Join(layerDirectoryName, instanceSeedFileName): validSeed}, []string{layerDirectoryName}, false},
		{"short seed", map[string][]byte{instanceSeedFileName: validSeed[:8]}, nil, false},
		{"uppercase seed", map[string][]byte{instanceSeedFileName: []byte("00112233445566778899AABBCCDDEEFF")}, nil, false},
		{"linked seed", nil, nil, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			if err := os.WriteFile(filepath.Join(directory, ownerRecordName), record, 0o600); err != nil {
				t.Fatal(err)
			}
			for _, name := range test.dirs {
				if err := os.Mkdir(filepath.Join(directory, name), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			for name, data := range test.files {
				if err := os.WriteFile(filepath.Join(directory, name), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if test.link {
				target := filepath.Join(t.TempDir(), "seed")
				if err := os.WriteFile(target, validSeed, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, filepath.Join(directory, instanceSeedFileName)); err != nil {
					t.Skipf("native symbolic links unavailable: %v", err)
				}
			}
			before := snapshotRuntimeTree(t, directory)
			got, err := InspectRetainedSchedulerIdentity(t.Context(), directory, owner, "")
			wantRetainedIdentity(t, got, err, RetainedSchedulerIdentity{Status: OwnerRecordConflict})
			wantRuntimeTreeUnchanged(t, directory, before)
		})
	}
}

func TestRetainedSchedulerIdentityDerivesFromTheSeed(t *testing.T) {
	t.Parallel()
	owner := DirectoryOwner{Product: "starport", Deployment: "team", Instance: "replica-1"}
	record, err := encodeOwnerRecord(owner, "")
	if err != nil {
		t.Fatal(err)
	}
	seed := "00112233445566778899aabbccddeeff"
	directory := t.TempDir()
	for name, data := range map[string]string{ownerRecordName: string(record), instanceSeedFileName: seed} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := InspectRetainedSchedulerIdentity(t.Context(), directory, owner, "")
	wantRetainedIdentity(t, got, err, RetainedSchedulerIdentity{
		Status: OwnerRecordMatches, Identity: persistentInstanceIdentity(seed, owner), Origin: SchedulerIdentityInstanceSeed,
	})
}
