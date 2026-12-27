package backup

// Room is what a pass did to make room for its snapshot once the capture had
// found the disk that holds the backups full (Result.Room), apart from the
// prune after a kept snapshot. Nothing makes room yet: every pass's is the
// zero Room.
type Room struct {
	// Full is the capture's error that called for room; nil says that none was
	// made.
	Full error
	// Prune is what the prune that made room did, its sweep's error included,
	// and PruneErr its keep-policy's error, as PruneContext answers them.
	Prune    PruneResult
	PruneErr error
	// Retried says that the capture was then tried once more.
	Retried bool
}
