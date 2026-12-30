package clientbench

// Request is the input usage of one model request.
type Request struct {
	Input      int `json:"input"`
	CacheRead  int `json:"cache_read"`
	CacheWrite int `json:"cache_write"`
}

// ReusedFromElsewhere counts the tokens a run read from a cache that it cannot have written
// itself: what each request after the first read beyond the whole of the request before it. It
// is zero when nothing after the fixed preamble and the first question came from another run.
// The first request's read is the preamble and is judged by comparing runs: it must not differ
// with the question.
func ReusedFromElsewhere(requests []Request) int {
	var foreign int
	for i := 1; i < len(requests); i++ {
		before := requests[i-1]
		if extra := requests[i].CacheRead - (before.Input + before.CacheRead + before.CacheWrite); extra > 0 {
			foreign += extra
		}
	}
	return foreign
}
