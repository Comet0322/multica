//go:build !windows

package daemon

import (
	"math"
	"syscall"

	"github.com/multica-ai/multica/server/internal/util"
)

// volumeSpace returns the bytes an unprivileged process can still write and
// the total size of the volume holding path.
func volumeSpace(path string) (free, total int64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	blockSize := util.SatUint64(st.Bsize)
	bytes := func(blocks uint64) int64 {
		if blockSize != 0 && blocks > math.MaxInt64/blockSize {
			return math.MaxInt64
		}
		return util.SatInt64(blocks * blockSize)
	}
	return bytes(util.SatUint64(st.Bavail)), bytes(util.SatUint64(st.Blocks)), nil
}
