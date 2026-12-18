package auth

import "testing"

func TestHashAndVerifyPassword(t *testing.T) {
	encoded, err := HashPassword("correct horse battery staple", FastArgonParams)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}

	ok, err := VerifyPassword(encoded, "correct horse battery staple")
	if err != nil {
		t.Fatalf("VerifyPassword: %v", err)
	}
	if !ok {
		t.Fatal("VerifyPassword = false, want true")
	}

	ok, err = VerifyPassword(encoded, "wrong password")
	if err != nil {
		t.Fatalf("VerifyPassword wrong: %v", err)
	}
	if ok {
		t.Fatal("VerifyPassword accepted the wrong password")
	}
}

func TestHashPasswordIsSalted(t *testing.T) {
	first, err := HashPassword("same password", FastArgonParams)
	if err != nil {
		t.Fatal(err)
	}
	second, err := HashPassword("same password", FastArgonParams)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("two hashes of the same password are identical; salt is not random")
	}
}

func TestVerifyRejectsMalformedHash(t *testing.T) {
	for _, encoded := range []string{"", "plaintext", "$argon2i$v=19$m=1,t=1,p=1$aa$bb"} {
		if _, err := VerifyPassword(encoded, "x"); err == nil {
			t.Errorf("VerifyPassword(%q) error = nil, want an error", encoded)
		}
	}
}

func TestHashPasswordRejectsEmptyPassword(t *testing.T) {
	if _, err := HashPassword("", FastArgonParams); err == nil {
		t.Fatal("HashPassword accepted an empty password")
	}
}

func TestTokensAreRandomAndHashed(t *testing.T) {
	first, firstHash, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("two tokens are identical")
	}
	if len(firstHash) != 32 {
		t.Fatalf("hash length = %d, want 32", len(firstHash))
	}
	if string(firstHash) == first {
		t.Fatal("hash equals the token")
	}
	if string(HashToken(first)) != string(firstHash) {
		t.Fatal("HashToken is not deterministic")
	}
}

func TestRoleAllows(t *testing.T) {
	cases := []struct {
		role     Role
		required Role
		want     bool
	}{
		{RoleOwner, RoleAdmin, true},
		{RoleAdmin, RoleAdmin, true},
		{RoleAdmin, RoleOwner, false},
		{RoleCashier, RoleAdmin, false},
		{RoleViewer, RoleCashier, false},
		{RoleCashier, RoleViewer, true},
	}
	for _, tc := range cases {
		if got := tc.role.Allows(tc.required); got != tc.want {
			t.Errorf("%s.Allows(%s) = %v, want %v", tc.role, tc.required, got, tc.want)
		}
	}
}
