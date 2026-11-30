package folders

import "syscall"

// Usage è lo spazio del disco, in byte.
type Usage struct {
	Total int64 `json:"total"`
	Free  int64 `json:"free"`
}

// Usage legge lo spazio del disco su cui sta la radice.
func (r Root) Usage() (Usage, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(r.path, &stat); err != nil {
		return Usage{}, err
	}
	block := int64(stat.Bsize)
	return Usage{Total: int64(stat.Blocks) * block, Free: int64(stat.Bavail) * block}, nil
}
