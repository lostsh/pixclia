//go:build !race

package raw

// raceEnabled scales the decode deadlines of the robustness tests.
const raceEnabled = false
