package balancer

import "time"

// maxSeconds is a hundred years, as good as never: far more would overflow a
// time.Duration into a negative one.
const maxSeconds = 100 * 365 * 24 * 3600

// seconds returns n seconds, n being a number from the configuration.
func seconds(n int) time.Duration {
	return time.Duration(min(int64(n), maxSeconds)) * time.Second
}
