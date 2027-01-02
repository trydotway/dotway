package service

// Detach starts a program that outlives the background Agent. An update stops
// that Agent and starts another one, so it cannot be a part of its service.
func Detach(description, program string, args ...string) error {
	return detach(description, program, args)
}
