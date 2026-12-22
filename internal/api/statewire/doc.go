// Package statewire holds the wire contract of shared listening state v1
// (B1041): its capability keys, headers, limits and error codes, the routes
// it reserves, and the typed JSON shapes those routes and the identified
// history upload take and answer. PROTOCOL.md's "Shared listening state v1
// (reserved, not served)" section is the contract; the goldens in testdata
// pin its bytes.
//
// It is reserved, not served. Nothing registers a route it names, no
// handler encodes a type it declares, and no /v1/health view advertises a
// key it reserves. Only tests import it, and it imports nothing outside
// the standard library. It has no init, holds no rows and keeps no state.
//
// Presence and types hold for every shape here:
//   - a key without omitempty is always present, and a list is [] when
//     empty, never null;
//   - a key with omitempty is optional, and an absent key means none,
//     never null or "";
//   - an optional number or bool is a pointer, so false and 0 are sent,
//     but where its zero means none: OutputTarget's members, as the
//     ordinary upload sends them, and AlbumKey.Year;
//   - generations, revisions, sequences and UnixNano times are int64 JSON
//     integers, which a client decodes as 64-bit integers, never through a
//     float (a value past 2^53 is exact only that way);
//   - IDs are lowercase UUID strings (36 characters, as playlist IDs), an
//     epoch 32 lowercase hexadecimal characters, a cursor opaque.
package statewire
