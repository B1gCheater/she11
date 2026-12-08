//go:build !windows

package fileinspect

// listRoots returns the POSIX root. The WebUI only shows the drive picker on
// Windows, but keeping a result here keeps the protocol uniform.
func listRoots() ([]Root, error) {
	return []Root{{Name: "/", Path: "/", Kind: KindDrive}}, nil
}
