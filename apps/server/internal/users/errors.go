package users

import "errors"

var (
	ErrNotFound = errors.New("users: not found")
	ErrInvalid  = errors.New("users: invalid input")
	ErrTaken    = errors.New("users: username taken")
)
