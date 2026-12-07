package auth

import (
	"context"
	_ "embed"
	"fmt"
	"strings"
	"unicode"
)

// Password policy for new passwords (ASVS V2.1.7): 12–128 characters, no composition rules,
// and none of the passwords an attacker tries first. CheckPassword is the offline part;
// CheckNewPassword adds the optional breach-corpus lookup (Users.Breach).

//go:embed common_passwords.txt
var commonPasswordsFile string

// commonPasswords holds the denylist; commonStems holds each entry without its trailing digits
// and symbols, so "Password2031!" is refused like "password2024".
var commonPasswords, commonStems = loadCommonPasswords()

func loadCommonPasswords() (list, stems map[string]struct{}) {
	list, stems = map[string]struct{}{}, map[string]struct{}{}
	for _, line := range strings.Split(commonPasswordsFile, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		list[line] = struct{}{}
		if s := passwordStem(line); len([]rune(s)) >= 4 {
			stems[s] = struct{}{}
		}
	}
	return list, stems
}

// passwordStem drops trailing digits, symbols and spaces.
func passwordStem(s string) string {
	return strings.TrimRightFunc(s, func(r rune) bool { return !unicode.IsLetter(r) })
}

// unleet undoes the usual character substitutions (p@ssw0rd → password).
var unleet = strings.NewReplacer("@", "a", "4", "a", "0", "o", "1", "i", "!", "i", "3", "e", "$", "s", "5", "s", "7", "t")

// Reasons a password is refused (PasswordError.Reason).
const (
	PasswordLength   = "length"
	PasswordRepeated = "repeated"
	PasswordCommon   = "common"
	PasswordContext  = "context"
	PasswordBreached = "breached"
)

// PasswordError is a refused new password. Message is shown to the user as is. It matches
// ErrWeakPassword with errors.Is.
type PasswordError struct {
	Reason  string
	Message string
}

func (e *PasswordError) Error() string        { return e.Message }
func (e *PasswordError) Is(target error) bool { return target == ErrWeakPassword }

// CheckPassword applies the offline policy to a new password for the account email (may be
// empty): length, one character or a short sequence repeated, the built-in list of common
// passwords (also with trailing digits and symbols removed and common substitutions undone),
// the e-mail address or its local part, and the product name.
func CheckPassword(pw, email string) error {
	n := len([]rune(pw))
	if n < MinPasswordLength || n > MaxPasswordLength {
		return &PasswordError{PasswordLength, fmt.Sprintf("password must be %d–%d characters long", MinPasswordLength, MaxPasswordLength)}
	}
	lower := strings.ToLower(pw)
	if repeatsShortUnit(lower) {
		return &PasswordError{PasswordRepeated, "password must not be one character or a short sequence repeated"}
	}
	if isCommonPassword(lower) {
		return &PasswordError{PasswordCommon, "this password is too common; choose a longer passphrase or a generated password"}
	}
	if strings.Contains(lower, "paymesh") {
		return &PasswordError{PasswordContext, `password must not contain "paymesh"`}
	}
	if containsEmail(lower, email) {
		return &PasswordError{PasswordContext, "password must not contain your e-mail address or be based on its name"}
	}
	return nil
}

// CheckNewPassword applies CheckPassword and, when Users.Breach is set, refuses a password
// found in the breach corpus. A failing breach lookup lets the password through (the checker
// logs it).
func (u *Users) CheckNewPassword(ctx context.Context, pw, email string) error {
	if err := CheckPassword(pw, email); err != nil {
		return err
	}
	if u.Breach != nil && u.Breach.Breached(ctx, pw) {
		return &PasswordError{PasswordBreached, "this password appears in a known data breach; choose a different one"}
	}
	return nil
}

func repeatsShortUnit(s string) bool {
	r := []rune(s)
	for unit := 1; unit <= 4 && unit < len(r); unit++ {
		if len(r)%unit != 0 {
			continue
		}
		same := true
		for i := unit; i < len(r) && same; i++ {
			same = r[i] == r[i-unit]
		}
		if same {
			return true
		}
	}
	return false
}

func isCommonPassword(lower string) bool {
	if _, ok := commonPasswords[lower]; ok {
		return true
	}
	if _, ok := commonPasswords[unleet.Replace(lower)]; ok {
		return true
	}
	// Substitutions are undone in the stem only, so trailing digits stay digits.
	stem := passwordStem(lower)
	if stem == "" {
		return false
	}
	_, ok1 := commonStems[stem]
	_, ok2 := commonStems[unleet.Replace(stem)]
	return ok1 || ok2
}

func lettersOnly(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) {
			return r
		}
		return -1
	}, s)
}

// containsEmail reports a password that contains the whole address, or whose letters are the
// letters of the address's local part (once or repeated): "jane.doe1990!" for jane.doe@….
func containsEmail(lower, email string) bool {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return false
	}
	if strings.Contains(lower, email) {
		return true
	}
	local, _, _ := strings.Cut(email, "@")
	want, got := lettersOnly(local), lettersOnly(lower)
	if len(want) < 3 || got == "" || len(got)%len(want) != 0 {
		return false
	}
	return strings.Repeat(want, len(got)/len(want)) == got
}
