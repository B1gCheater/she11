package fileinspect

// Root is one filesystem entry point. Windows returns drive letters; other
// platforms return "/". The WebUI renders these as the "This PC" view.
type Root struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	Kind  string `json:"kind"`
	Label string `json:"label,omitempty"`
	Total int64  `json:"total,omitempty"`
	Free  int64  `json:"free,omitempty"`
}

// RootsResult is the file_roots payload.
type RootsResult struct {
	Roots []Root `json:"roots"`
}

// Roots lists the filesystem entry points the client can browse.
func Roots() (*RootsResult, error) {
	roots, err := listRoots()
	if err != nil {
		return nil, err
	}
	return &RootsResult{Roots: roots}, nil
}
