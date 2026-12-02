package directmedia

import "net/http"

// HoldEndedForTest is closed once the renewer of the eligible body that
// body, a writer Admit answered, writes has returned.
func HoldEndedForTest(body http.ResponseWriter) <-chan struct{} {
	return body.(*countingWriter).hold.done
}
