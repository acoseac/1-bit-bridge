package statewire

// Choice is an ordinary backup a sender chooses to share or not: a key of
// SenderChoices and a word of SenderStatus.Supported.
type Choice string

// Scope is a category of linked state, which a membership enrolls, an
// inventory counts and an operation changes.
type Scope string

// The keys /v1/health's features would advertise, three independent gates,
// none implied by pairing or by another: historyEventIds while the
// identified upload is served, rendererHistory while the bridge's own
// player captures what it plays, and stateLinkV1 only while a link is
// configured and complete. Nothing advertises one yet.
const (
	FeatureHistoryEventIDs = "historyEventIds"
	FeatureRendererHistory = "rendererHistory"
	FeatureStateLinkV1     = "stateLinkV1"
)

// The request headers the contract reads: the app's version, one value a
// sender's routes compare with ClientVersionFloor by numeric components,
// left to right, which alone never qualifies a sender; and a protected
// write's routing generation, one line in decimal, the same on every
// resend.
const (
	HeaderClientVersion           = "X-Client-Version"
	HeaderBackupRoutingGeneration = "X-Backup-Routing-Generation"
)

// ClientVersionFloor is the least X-Client-Version that may qualify as a
// sender: empty, since no release of the app sends the contract yet.
const ClientVersionFloor = ""

// The authorities a route is held to (Route.Authority, and a membership's
// caller): ordinary, a paired bearer as today; state, an assigned tenant
// with a home key-bound grant; linked, a paired bearer on a bound device
// the owner enrolled for the link and the category; console, the home
// bridge's loopback console alone.
const (
	AuthorityOrdinary = "ordinary"
	AuthorityState    = "state"
	AuthorityLinked   = "linked"
	AuthorityConsole  = "console"
)

// The limits. An identified batch past either of its own is refused whole,
// 413 request_too_large; a state history batch or page holds at most
// HistoryMaxEvents events and a changes page ChangesMaxEntries entries,
// each at most PageMaxBytes; a document at most DocumentMaxBytes; and a
// committed receipt is answered again for ReceiptRetentionDays.
const (
	IdentifiedBatchMaxEvents = 200
	IdentifiedBatchMaxBytes  = 4 << 20
	HistoryMaxEvents         = 200
	ChangesMaxEntries        = 250
	PageMaxBytes             = 512 << 10
	DocumentMaxBytes         = 16 << 20
	ReceiptRetentionDays     = 90
)

// The error codes the contract adds to PROTOCOL.md's table, each reserved
// there: no route sends one yet.
const (
	CodeSenderQualificationRequired = "sender_qualification_required" // 403, a pending bearer's request
	CodeBackupRoutingStale          = "backup_routing_stale"          // 403, a routing generation not current
	CodeOperationIDConflict         = "operation_id_conflict"         // 409, an ID resent with other intent bytes
	CodeStateReset                  = "state_reset"                   // 410, a generation that is gone
	CodeRequestTooLarge             = "request_too_large"             // 413, a batch past its limits
)

// The choices, one for each ordinary backup.
const (
	ChoiceFavorites Choice = "favorites"
	ChoicePlaylists Choice = "playlists"
	ChoiceHistory   Choice = "history"
)

// The scopes of linked state.
const (
	ScopeFavorites Scope = "favorites"
	ScopePlaylists Scope = "playlists"
	ScopeHistory   Scope = "history"
)

// The states of a bearer as a sender: pending from its pairing, rotation
// or replacement until its first choices are accepted, qualified after.
// A pending bearer may use GET /v1/health and the sender's routes alone.
const (
	SenderPending   = "pending"
	SenderQualified = "qualified"
)

// Route is a route the contract reserves: its method, its path pattern as
// net/http's mux writes one, the query parameter it reads, the authority
// it is held to and the request headers it requires. Nothing registers it.
type Route struct {
	Method    string   `json:"method"`
	Path      string   `json:"path"`
	Query     string   `json:"query,omitempty"`
	Authority string   `json:"authority"`
	Headers   []string `json:"headers,omitempty"`
}

// Routes are the reserved routes in PROTOCOL.md's order: the eight reads
// and the operations write under each of /v1/state/, /v1/linked/ and
// /api/linked/, the hosted state's history batch, the sender's two routes
// and the identified history upload. Each call returns a list of its own.
func Routes() []Route {
	var out []Route
	for _, p := range []struct{ prefix, authority string }{
		{"/v1/state/", AuthorityState}, {"/v1/linked/", AuthorityLinked}, {"/api/linked/", AuthorityConsole},
	} {
		for _, path := range []string{"membership", "inventory", "changes", "history", "favorites", "playlists",
			"playlists/{id}", "mappings"} {
			r := Route{Method: "GET", Path: p.prefix + path, Authority: p.authority}
			if path == "changes" || path == "history" {
				r.Query = "cursor"
			}
			out = append(out, r)
		}
		out = append(out, Route{Method: "POST", Path: p.prefix + "operations", Authority: p.authority})
	}
	return append(out, Route{Method: "POST", Path: "/v1/state/history/batch", Authority: AuthorityState},
		Route{Method: "GET", Path: "/v1/backup/sender", Authority: AuthorityOrdinary, Headers: []string{HeaderClientVersion}},
		Route{Method: "POST", Path: "/v1/backup/sender", Authority: AuthorityOrdinary, Headers: []string{HeaderClientVersion}},
		Route{Method: "POST", Path: "/v1/history/identified-batch", Authority: AuthorityOrdinary,
			Headers: []string{HeaderBackupRoutingGeneration}})
}

// ProtectedWrites are the ordinary writes that, once sender qualification
// ships, require X-Backup-Routing-Generation beside their own checks, in
// PROTOCOL.md's order. Each call returns a list of its own.
func ProtectedWrites() []Route {
	out := []Route{{Method: "PUT", Path: "/v1/playlists/{id}"}, {Method: "DELETE", Path: "/v1/playlists/{id}"},
		{Method: "PUT", Path: "/v1/favorites"}, {Method: "POST", Path: "/v1/history/batch"},
		{Method: "POST", Path: "/v1/history/identified-batch"}}
	for i := range out {
		out[i].Authority, out[i].Headers = AuthorityOrdinary, []string{HeaderBackupRoutingGeneration}
	}
	return out
}

// SenderStatus answers GET /v1/backup/sender: the bearer's state as a
// sender, the choices this bridge supports in Choice order, and the
// routing generation a choice is made against.
type SenderStatus struct {
	Status            string   `json:"status"`
	Supported         []Choice `json:"supported"`
	RoutingGeneration int64    `json:"routingGeneration"`
}

// SenderChoices hold an explicit true or false for every choice the bridge
// supports and nothing else: one omitted, unknown or unsupported is 400
// bad_request, and every choice false qualifies a sender too.
type SenderChoices struct {
	Favorites *bool `json:"favorites,omitempty"`
	Playlists *bool `json:"playlists,omitempty"`
	History   *bool `json:"history,omitempty"`
}

// SenderChoice is POST /v1/backup/sender's body, the routing generation
// the sender read and its choices, and its answer, the generation they
// stand at and the choices accepted, bound to the bearer and its device.
// A change of choices advances the generation, the same choices at the
// current one answer as they stand, and any other generation is 403
// backup_routing_stale with no effect.
type SenderChoice struct {
	RoutingGeneration int64         `json:"routingGeneration"`
	Choices           SenderChoices `json:"choices"`
}
