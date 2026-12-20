package server

import (
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// Every chat {param: ...} the instructions name is one the chat tool takes,
// so no session is told to make a call that fails (Iris F30, TODO #374).
func TestTheInstructionsNameOnlyChatParamsThatExist(t *testing.T) {
	srv, _ := chatServer(t)
	known := map[string]bool{}
	ty := reflect.TypeFor[ChatInput]()
	for i := range ty.NumField() {
		name, _, _ := strings.Cut(ty.Field(i).Tag.Get("json"), ",")
		known[name] = true
	}
	named := regexp.MustCompile(`chat \{(\w+):`).FindAllStringSubmatch(srv.serverInstructions(), -1)
	if len(named) == 0 {
		t.Fatal("the instructions name no chat parameter: the test reads nothing")
	}
	for _, m := range named {
		if !known[m[1]] {
			t.Errorf("the instructions name chat {%s: ...}, which the chat tool does not take", m[1])
		}
	}
}
