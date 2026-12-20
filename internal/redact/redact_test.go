package redact

import "testing"

// Iris's and Leto's cases (#31881/#31887, #1011, #1012) and what must stay
// as it is.
func TestCommandMasksNamedSecrets(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"GITHUB_TOKEN=ghp_abc123 make check", "GITHUB_TOKEN=*** make check"},
		{"export AWS_SECRET_ACCESS_KEY='a b c'; go test", "export AWS_SECRET_ACCESS_KEY=***; go test"},
		{"set DB_PASSWORD=hunter22&& run", "set DB_PASSWORD=***&& run"},
		{"$env:API_KEY=\"x y\"; ./build.cmd", "$env:API_KEY=***; ./build.cmd"},
		{"mysql --password=hunter22 -u root", "mysql --password=*** -u root"},
		{"tool --token abc.def --verbose", "tool --token *** --verbose"},
		{"tool --api-key=sk-123", "tool --api-key=***"},
		{"curl -H 'Authorization: Bearer eyJhbGciOi.x.y' https://x", "curl -H 'Authorization: ***' https://x"},
		{"curl -H \"authorization: token gh1234567890\" u", "curl -H \"authorization: ***\" u"},
		{"curl -H 'X: Bearer eyJhbGciOiJIUzI1' u", "curl -H 'X: Bearer ***' u"},
		{"git clone https://mike:s3cr3t@github.com/a/b", "git clone https://***@github.com/a/b"},
		{"MY_AUTH=1 NPM_CONFIG_AUTHTOKEN=x cmd", "MY_AUTH=*** NPM_CONFIG_AUTHTOKEN=*** cmd"},
		// Leto #1011 m1
		{"curl -u mike:hunter22 https://api.x", "curl -u mike:*** https://api.x"},
		{"curl --user=mike:hunter22 https://api.x", "curl --user=mike:*** https://api.x"},
		{"curl -H 'X-Api-Key: sk-live-123' https://x", "curl -H 'X-Api-Key: ***' https://x"},
		{"curl -d '{\"password\":\"hunter22\"}' https://x", "curl -d '{\"password\":\"***\"}' https://x"},
		{"curl -d \"{\\\"password\\\":\\\"hunter22\\\"}\" https://x", "curl -d \"{\\\"password\\\":\\\"***\\\"}\" https://x"},
		{"python -c \"os.environ['API_TOKEN']='x'\"", "python -c \"os.environ['API_TOKEN']=***\""},
		{"aws configure set aws_secret_access_key abc", "aws configure set aws_secret_access_key ***"},
		// Iris #1012 m1, m2
		{"git clone https://ghp_0123456789abcdefghijABCDEFGHIJ012345@github.com/x/y", "git clone https://***@github.com/x/y"},
		{"curl https://x -H 'x: sk-live-0123456789abcdefghij'", "curl https://x -H 'x: ***'"},
		{"echo ghp_0123456789abcdefghijABCDEFGHIJ012345 | gh auth login --with-token", "echo *** | gh auth login --with-token"},
		{"call eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N", "call ***"},
		{"aws s3 ls --profile x AKIAIOSFODNN7EXAMPLE", "aws s3 ls --profile x ***"},
		// Leto #1011 n1, n2
		{"PASSPHRASE=open-sesame GH_PAT=abc123 gpg", "PASSPHRASE=*** GH_PAT=*** gpg"},
		{"openssl pkcs12 -in a.p12 -passin pass:hunter22 -out b", "openssl pkcs12 -in a.p12 -passin pass:*** -out b"},
		{"git commit -m 'Basic support for the LAN page'", "git commit -m 'Basic support for the LAN page'"},
		{"curl -H 'X: Basic dXNlcjpwYXNz' u", "curl -H 'X: Basic ***' u"},
		// Unchanged (Leto #1011 m2 and others): no secret's name.
		{"make tidy > build/tidy-auth.log 2>&1", "make tidy > build/tidy-auth.log 2>&1"},
		{"ssh-keygen -f id -N ''", "ssh-keygen -f id -N ''"},
		{"gh auth login --with-token < tok.txt", "gh auth login --with-token < tok.txt"},
		{"git log --author=Mike", "git log --author=Mike"},
		{"GOFLAGS=-p=4 go test ./... -count=1", "GOFLAGS=-p=4 go test ./... -count=1"},
		{"KIRI_BUILD_ARGS=kiri-tests-ui ./build.cmd debug > build/ui.log", "KIRI_BUILD_ARGS=kiri-tests-ui ./build.cmd debug > build/ui.log"},
		{"git log --oneline -3 && git push origin HEAD", "git log --oneline -3 && git push origin HEAD"},
		{"git checkout 3b5b0c4b9d2f6e1a8c7d0e5f4a3b2c1d0e9f8a7b", "git checkout 3b5b0c4b9d2f6e1a8c7d0e5f4a3b2c1d0e9f8a7b"},
		{"cat src/keys/KeyMap.h; ls hotkeys.marker", "cat src/keys/KeyMap.h; ls hotkeys.marker"},
		{"go test ./internal/server/ -run 'TestThePassword'", "go test ./internal/server/ -run 'TestThePassword'"},
		{"https://github.com/a/b.git", "https://github.com/a/b.git"},
		{"", ""},
	} {
		if got := Command(c.in); got != c.want {
			t.Errorf("Command(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

// The server's own secrets are masked wherever they stand (Iris #1012 m3).
func TestTheServersOwnSecretValuesAreMasked(t *testing.T) {
	t.Cleanup(func() { SetValues() })
	SetValues("s3cret-token-value", "short", "")
	if got := Command("curl -H x:s3cret-token-value http://127.0.0.1/mcp; echo short"); got != "curl -H x:*** http://127.0.0.1/mcp; echo short" {
		t.Errorf("got %q", got)
	}
	SetValues()
	if got := Command("echo s3cret-token-value"); got != "echo s3cret-token-value" {
		t.Errorf("after clearing: %q", got)
	}
}

func TestSecretNames(t *testing.T) {
	for name, want := range map[string]bool{
		"GITHUB_TOKEN": true, "authToken": true, "NPM_CONFIG_AUTHTOKEN": true, "db.password": true, "X-Api-Key": true,
		"--api-key": true, "$env:SECRET": true, "MY_AUTH": true, "apiKey": true,
		"author": false, "--author": false, "hotkeys": false, "keyboard": false, "GOFLAGS": false, "monkey": false,
	} {
		if got := Secret(name); got != want {
			t.Errorf("Secret(%q) = %v, want %v", name, got, want)
		}
	}
}
