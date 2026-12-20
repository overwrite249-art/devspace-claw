//go:build !windows

package lannet

import "errors"

// NetworkCategories has no source outside Windows: the chat's LAN listener
// stays closed there (AllPrivate is false).
func NetworkCategories() ([]Category, error) {
	return nil, errors.New("network categories are read on Windows only")
}

// Listenable has no source outside Windows either: nothing is listened on.
func Listenable() ([]Local, error) {
	return nil, errors.New("network categories are read on Windows only")
}
