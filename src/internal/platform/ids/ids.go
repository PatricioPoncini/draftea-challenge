package ids

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"time"

	"github.com/google/uuid"
)

const (
	v7Version        = 7
	v7Variant        = 0x80
	timestampBytes   = 6
	versionByteIndex = 6
	variantByteIndex = 8
	versionMask      = 0x0f
	variantMask      = 0x3f
	millisShift      = 16
)

func New() (uuid.UUID, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.Nil, fmt.Errorf("new uuidv7: %w", err)
	}
	return id, nil
}

// NewV7At builds a UUIDv7 whose embedded time is t, as a client would at time t.
func NewV7At(t time.Time) (uuid.UUID, error) {
	var id uuid.UUID
	if _, err := rand.Read(id[timestampBytes:]); err != nil {
		return uuid.Nil, fmt.Errorf("read random bytes: %w", err)
	}
	var ts [8]byte
	binary.BigEndian.PutUint64(ts[:], uint64(t.UnixMilli())<<millisShift)
	copy(id[:timestampBytes], ts[:timestampBytes])
	id[versionByteIndex] = id[versionByteIndex]&versionMask | v7Version<<4
	id[variantByteIndex] = id[variantByteIndex]&variantMask | v7Variant
	return id, nil
}

// TimeOf returns the creation time embedded in a UUIDv7.
func TimeOf(id uuid.UUID) time.Time {
	sec, nsec := id.Time().UnixTime()
	return time.Unix(sec, nsec).UTC()
}

func IsV7(id uuid.UUID) bool {
	return id.Version() == v7Version && id.Variant() == uuid.RFC4122
}
