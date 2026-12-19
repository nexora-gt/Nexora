package identity

import (
	"fmt"

	"github.com/google/uuid"
)

// NewID returns a time-ordered UUIDv7 string.
func NewID() string {
	id, err := uuid.NewV7()
	if err != nil {
		// NewV7 only fails if the system random source fails.
		panic(fmt.Sprintf("generate uuidv7: %v", err))
	}
	return id.String()
}
