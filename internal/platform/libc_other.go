//go:build !linux

package platform

func detectHostLibc() string {
	return ""
}
