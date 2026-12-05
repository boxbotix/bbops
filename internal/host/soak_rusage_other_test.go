//go:build !unix

package host_test

func readProcessCPUTime() (int64, bool) {
	return 0, false
}
