//go:build !darwin

package cookieimport

func readKeychain(string) ([]byte, error) { return nil, ErrUnsupported }
