package statewire

// PublicationRequest is internal, the hosted bridge's confirmation that it
// published a link's changes from PublishedHead to Head under its grant,
// the tenant's incarnation, the generations it holds and each category's.
// No route carries it: its contract is this type and its golden.
type PublicationRequest struct {
	TenantIncarnation   string              `json:"tenantIncarnation"`
	Grant               string              `json:"grant"`
	Generations         Generations         `json:"generations"`
	CategoryGenerations CategoryGenerations `json:"categoryGenerations"`
	PublishedHead       int64               `json:"publishedHead"`
	Head                int64               `json:"head"`
}

// CategoryGenerations are internal: the generation each category of the
// link had when a confirmation was made, a confirmation under one that is
// no longer its category's refused generation_changed, its head unmoved.
// Generations.History stays the history's clear generation.
type CategoryGenerations struct {
	Favorites int64 `json:"favorites"`
	Playlists int64 `json:"playlists"`
	History   int64 `json:"history"`
}

// PublicationResend is an identical resend of the last confirmation, which
// is acknowledged at the head it confirmed only while the incarnation, the
// grant, the authority, the generations and each category's generation
// still agree; otherwise it is refused, the published head unmoved.
type PublicationResend = PublicationRequest

// PublicationAck acknowledges a confirmation once the grant's published
// head is durable.
type PublicationAck struct {
	Grant         string `json:"grant"`
	PublishedHead int64  `json:"publishedHead"`
}

// PublicationRefusal refuses a confirmation, naming the grant's published
// head.
type PublicationRefusal struct {
	Error         string `json:"error"`
	PublishedHead int64  `json:"publishedHead"`
}

// The refusals of a confirmation: a head behind the published one, another
// publishedHead than the grant's, and an incarnation, grant, generation or
// authority that is no longer the one confirmed under.
const (
	RefusalUnexpectedHead     = "unexpected_head"
	RefusalRegressingHead     = "regressing_head"
	RefusalIncarnationChanged = "incarnation_changed"
	RefusalGrantNotLive       = "grant_not_live"
	RefusalGenerationChanged  = "generation_changed"
	RefusalAuthorityEnded     = "authority_ended"
)
