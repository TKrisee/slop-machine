package bench

import (
	"math/rand/v2"
	"slices"
	"time"
)

// What a task takes of a computer until the measurement can show it, the same
// amount on every one: two cores as fast as an Apple M1's, and 3 GB of memory.
const (
	taskPower  = 2 * 6500 // see CoreSpeed
	taskMemory = 3 << 30
)

// Room is how many more tasks a computer has room for, by its free cores and how
// fast one is, or by its free memory in bytes when that is less.
func Room(freeCores, speed, freeMemory float64) float64 {
	return min(freeCores*speed/taskPower, freeMemory/taskMemory)
}

// Small reports whether a computer with this much memory in all can't take even
// one task.
func Small(memory uint64) bool { return memory < taskMemory }

// CoreSpeed is how often in a second one core sorts 4096 numbers. It takes 20 ms,
// and what else the computer does can only make that look slower, so the best of
// several counts.
func CoreSpeed() float64 {
	random := rand.New(rand.NewPCG(1, 2))
	numbers, sorted := make([]uint64, 4096), make([]uint64, 4096)
	for i := range numbers {
		numbers[i] = random.Uint64()
	}
	start := time.Now()
	for before := start; start.Equal(before); { // the clock of Windows moves in steps of up to 16 ms
		start = time.Now()
	}
	for times := 1.0; ; times++ {
		copy(sorted, numbers)
		slices.Sort(sorted)
		if took := time.Since(start); took >= 20*time.Millisecond {
			return times / took.Seconds()
		}
	}
}
