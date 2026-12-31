// Package uploadhttp is what the bridge's two servers share of taking an
// upload over HTTP: the reading of a chunk's Content-Digest header, and the
// body reader whose read deadline rolls forward while bytes arrive. The console
// (internal/admin) and the API server (internal/api) both import it, so neither
// keeps a copy of its own and the console never imports the API.
package uploadhttp
