package usage

import "time"

// KeepEvery renews holds every `every` until the returned function restores the default.
func KeepEvery(every time.Duration) func() {
	previous := keepEvery
	keepEvery = every
	return func() { keepEvery = previous }
}
