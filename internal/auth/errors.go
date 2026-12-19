package auth

import "errors"

var (
	ErrInvalidCredentials   = errors.New("invalid credentials")
	ErrRegistrationDisabled = errors.New("registration is disabled")
	ErrUsernameTaken        = errors.New("username is already taken")
	ErrInvalidPassword      = errors.New("password must be between 10 and 256 characters")
	ErrSessionNotFound      = errors.New("session not found")
	ErrTokenNotFound        = errors.New("token not found")
	ErrInvalidToken         = errors.New("invalid token")
	ErrEmailTaken           = errors.New("email is already in use")
	ErrInvalidEmail         = errors.New("invalid email address")
	ErrPasskeyNotFound      = errors.New("passkey not found")
	ErrPasskeyExists        = errors.New("passkey is already registered")
	ErrPasskeyUnavailable   = errors.New("no passkeys are registered for this account")
	ErrPasskeyChallenge     = errors.New("passkey challenge is missing or expired")
	ErrPasskeyVerification  = errors.New("passkey verification failed")
	ErrTOTPRequired         = errors.New("two-factor authentication code required")
)
