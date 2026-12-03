package runtime

import (
	"bytes"
	"context"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/agentstation/starmap/pkg/errors"
)

// OwnerRecordStatus describes a stored binding, not an active lock or seed verification.
type OwnerRecordStatus string

const (
	// OwnerRecordMatches means the canonical record matches the configured owner and identity override.
	OwnerRecordMatches OwnerRecordStatus = "matches"
	// OwnerRecordAbsent means the selected directory or record does not exist.
	OwnerRecordAbsent OwnerRecordStatus = "absent"
	// OwnerRecordConflict means the record or directory is invalid or has another binding.
	OwnerRecordConflict OwnerRecordStatus = "conflict"
	// OwnerRecordUnavailable means the metadata or bounded record read failed.
	OwnerRecordUnavailable OwnerRecordStatus = "unavailable"
	// OwnerRecordUnverified means the native inspection adapter is unavailable.
	OwnerRecordUnverified OwnerRecordStatus = "unverified"
)

// SchedulerIdentityOrigin names the setting or record that defines a retained scheduler identity.
type SchedulerIdentityOrigin string

const (
	// SchedulerIdentityConfigured means the owner record binds the configured identity override.
	SchedulerIdentityConfigured SchedulerIdentityOrigin = "configured"
	// SchedulerIdentityInstanceSeed means the identity derives from the retained instance seed and the owner.
	SchedulerIdentityInstanceSeed SchedulerIdentityOrigin = "instance_seed"
)

// RetainedSchedulerIdentity reports the scheduler identity that a runtime directory retains.
// Identity and Origin have values only when Status is OwnerRecordMatches.
// OwnerRecordAbsent means the directory, owner record, or instance seed does not exist yet,
// so the next Open selects the identity.
type RetainedSchedulerIdentity struct {
	Status   OwnerRecordStatus
	Identity string
	Origin   SchedulerIdentityOrigin
}

// InspectDirectoryOwnerRecord compares one bounded canonical record without writes or locks.
// It does not read the seed or verify active ownership, migration completion, or fleet fencing.
func InspectDirectoryOwnerRecord(ctx context.Context, directory string, owner DirectoryOwner, identity string) (OwnerRecordStatus, error) {
	status, root, err := inspectOwnerDirectory(ctx, directory, owner, identity)
	if root != nil {
		_ = root.Close()
	}
	return status, err
}

// InspectRetainedSchedulerIdentity reads the scheduler identity that Open would use
// for the directory, without writes or locks. It accepts an active runtime.
// The configured value is the identity override. Pass an empty value when the deployment has no override.
// A record that binds another owner or another override reports OwnerRecordConflict.
// The result does not verify active ownership, migration completion, or fleet fencing.
func InspectRetainedSchedulerIdentity(ctx context.Context, directory string, owner DirectoryOwner, configured string) (RetainedSchedulerIdentity, error) {
	status, root, err := inspectOwnerDirectory(ctx, directory, owner, configured)
	if root != nil {
		defer func() { _ = root.Close() }()
	}
	if err != nil || status != OwnerRecordMatches {
		return RetainedSchedulerIdentity{Status: status}, err
	}
	if identity := strings.TrimSpace(configured); identity != "" {
		return RetainedSchedulerIdentity{Status: OwnerRecordMatches, Identity: identity, Origin: SchedulerIdentityConfigured}, nil
	}
	seed, status := inspectInstanceSeed(root)
	if err := ctx.Err(); err != nil {
		return RetainedSchedulerIdentity{Status: OwnerRecordUnavailable}, err
	}
	if status != OwnerRecordMatches {
		return RetainedSchedulerIdentity{Status: status}, nil
	}
	return RetainedSchedulerIdentity{Status: OwnerRecordMatches, Identity: persistentInstanceIdentity(seed, owner), Origin: SchedulerIdentityInstanceSeed}, nil
}

// inspectOwnerDirectory returns the opened root only when the record matches.
func inspectOwnerDirectory(ctx context.Context, directory string, owner DirectoryOwner, identity string) (OwnerRecordStatus, *os.Root, error) {
	if ctx == nil {
		return OwnerRecordUnavailable, nil, &errors.ValidationError{Field: "context", Message: "is required"}
	}
	if err := ctx.Err(); err != nil {
		return OwnerRecordUnavailable, nil, err
	}
	if !filepath.IsAbs(directory) {
		return OwnerRecordUnavailable, nil, &errors.ValidationError{Field: "runtime.directory", Message: "must be absolute"}
	}
	if err := owner.Validate(); err != nil {
		return OwnerRecordUnavailable, nil, err
	}
	if !ownerRecordInspectionSupported {
		return OwnerRecordUnverified, nil, nil
	}
	encoded, err := encodeOwnerRecord(owner, identity)
	if err != nil {
		return OwnerRecordUnavailable, nil, err
	}
	info, err := os.Lstat(directory)
	if err != nil {
		return ownerInspectionError(err), nil, nil
	}
	if !info.IsDir() {
		return OwnerRecordConflict, nil, nil
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return ownerInspectionError(err), nil, nil
	}
	actual, err := root.Stat(".")
	current, currentErr := os.Lstat(directory)
	if err != nil || currentErr != nil || !current.IsDir() || !os.SameFile(info, actual) || !os.SameFile(info, current) {
		_ = root.Close()
		return OwnerRecordUnavailable, nil, nil
	}
	raw, status := inspectRecordFile(root, ownerRecordName, ownerRecordMaxBytes)
	if err := ctx.Err(); err != nil {
		_ = root.Close()
		return OwnerRecordUnavailable, nil, err
	}
	if status == OwnerRecordMatches && !bytes.Equal(raw, encoded) {
		status = OwnerRecordConflict
	}
	if status != OwnerRecordMatches {
		_ = root.Close()
		return status, nil, nil
	}
	return OwnerRecordMatches, root, nil
}

// inspectInstanceSeed follows the seed checks of Open without the directory sync.
func inspectInstanceSeed(root *os.Root) (string, OwnerRecordStatus) {
	if _, err := root.Lstat(filepath.Join(layerDirectoryName, instanceSeedFileName)); err == nil {
		return "", OwnerRecordConflict
	} else if !os.IsNotExist(err) {
		return "", OwnerRecordUnavailable
	}
	size := int64(hex.EncodedLen(instanceSeedBytes))
	raw, status := inspectRecordFile(root, instanceSeedFileName, size)
	if status == OwnerRecordAbsent {
		// Open refuses existing layer state without a seed.
		if _, err := root.Lstat(layerDirectoryName); err == nil {
			return "", OwnerRecordConflict
		} else if !os.IsNotExist(err) {
			return "", OwnerRecordUnavailable
		}
		return "", OwnerRecordAbsent
	}
	if status != OwnerRecordMatches {
		return "", status
	}
	decoded, err := hex.DecodeString(string(raw))
	if int64(len(raw)) != size || err != nil || len(decoded) != instanceSeedBytes || hex.EncodeToString(decoded) != string(raw) {
		return "", OwnerRecordConflict
	}
	return string(raw), OwnerRecordMatches
}

// inspectRecordFile reads one regular file without following links.
// OwnerRecordMatches here means only that the bounded read succeeded.
func inspectRecordFile(root *os.Root, name string, limit int64) ([]byte, OwnerRecordStatus) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, ownerInspectionError(err)
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, OwnerRecordConflict
	}
	file, err := openRecordForInspection(root, name)
	if err != nil {
		return nil, ownerInspectionError(err)
	}
	defer func() { _ = file.Close() }()
	actual, err := file.Stat()
	current, currentErr := root.Lstat(name)
	if err != nil || currentErr != nil || !actual.Mode().IsRegular() || !current.Mode().IsRegular() || !os.SameFile(info, actual) || !os.SameFile(info, current) {
		return nil, OwnerRecordUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, OwnerRecordUnavailable
	}
	return raw, OwnerRecordMatches
}

func ownerInspectionError(err error) OwnerRecordStatus {
	if os.IsNotExist(err) {
		return OwnerRecordAbsent
	}
	return OwnerRecordUnavailable
}
