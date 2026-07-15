package tools

import "testing"

func TestParseQuestions(t *testing.T) {
	script := `x="{{How much?|amount}}"; y="{{domain}}"; z="{{Again|amount}}"; w="{{Name?|who}}"`
	qs := ParseQuestions(script)
	if len(qs) != 2 {
		t.Fatalf("expected 2 distinct questions, got %d: %+v", len(qs), qs)
	}
	if qs[0].Key != "amount" || qs[0].Prompt != "How much?" {
		t.Errorf("first question wrong: %+v", qs[0])
	}
	if qs[1].Key != "who" || qs[1].Prompt != "Name?" {
		t.Errorf("second question wrong: %+v", qs[1])
	}
}

func TestSubstituteAnswers(t *testing.T) {
	script := `a="{{How much?|amount}}" b="{{Again|amount}}" c="{{domain}}"`
	got := SubstituteAnswers(script, map[string]string{"amount": "42"})
	want := `a="42" b="42" c="{{domain}}"` // {{domain}} is a built-in, left untouched here
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestSubstituteAnswersSSHPubKey(t *testing.T) {
	script := "echo '{{sshpubkey}}' >> auth"
	got := SubstituteAnswers(script, map[string]string{"sshpubkey": "ssh-ed25519 AAAA me"})
	if got != "echo 'ssh-ed25519 AAAA me' >> auth" {
		t.Fatalf("sshpubkey not substituted: %q", got)
	}
}

func TestParseQuestionsSSHPubKey(t *testing.T) {
	qs := ParseQuestions("k={{sshpubkey}}")
	if len(qs) != 1 || qs[0].Key != "sshpubkey" {
		t.Fatalf("expected an sshpubkey question, got %+v", qs)
	}
}

func TestSeedBuiltinsWritesFiles(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := SeedBuiltins(); err != nil {
		t.Fatal(err)
	}
	list, err := List()
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, x := range list {
		names[x.Name] = true
	}
	for _, want := range []string{"install-docker", "install-nginx", "install-certbot", "nginx-http-config", "install-ssh-key"} {
		if !names[want] {
			t.Errorf("built-in %q not seeded; got %v", want, names)
		}
	}
	// install-ssh-key uses the sshpubkey picker.
	for _, x := range list {
		if x.Name == "install-ssh-key" {
			body, _ := ReadScript(x)
			if qs := ParseQuestions(body); len(qs) == 0 {
				t.Errorf("install-ssh-key should have an sshpubkey question")
			}
		}
	}
}
