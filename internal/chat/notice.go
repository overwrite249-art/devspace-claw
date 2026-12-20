package chat

import (
	"errors"
	"fmt"
	"strings"
)

// Announce tells the room (the user and every agent) something the server
// did on its own, such as granting a build slot (TODO #75): a note of kind
// KindRoom from no agent, asking nothing.
func (s *Store) Announce(text string) (Message, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Message{}, errors.New("message is empty")
	}
	if len(text) > MaxText {
		return Message{}, fmt.Errorf("message is %d bytes; the limit is %d", len(text), MaxText)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Message{}, ErrClosed
	}
	m, err := s.postLocked(Message{From: FromAgent, To: ToAll, Kind: KindRoom, Via: "server", Text: text})
	if err != nil {
		return Message{}, err
	}
	s.bumpLocked()
	return m, nil
}

// Tell tells one agent something the server itself has to say to it alone,
// such as a reminder to sign off (TODO #373): a note of kind KindRoom from
// no agent.
func (s *Store) Tell(to, text string) (Message, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Message{}, errors.New("message is empty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Message{}, ErrClosed
	}
	a := s.agentNamed(to)
	if a == nil {
		return Message{}, fmt.Errorf("%w %q", ErrNoAgent, to)
	}
	m, err := s.postLocked(Message{From: FromAgent, To: a.Name, Kind: KindRoom, Via: "server", Text: text})
	if err != nil {
		return Message{}, err
	}
	s.bumpLocked()
	return m, nil
}

// Notice tells the user something the server itself saw, such as a sign-in
// from outside (TODO #336): a note of kind KindRoom from no agent, to the user
// only, asking nothing. Agents do not get it.
func (s *Store) Notice(text string) (Message, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Message{}, errors.New("message is empty")
	}
	if len(text) > MaxText {
		return Message{}, fmt.Errorf("message is %d bytes; the limit is %d", len(text), MaxText)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return Message{}, ErrClosed
	}
	m, err := s.postLocked(Message{From: FromAgent, Kind: KindRoom, Via: "server", Text: text})
	if err != nil {
		return Message{}, err
	}
	s.bumpLocked()
	return m, nil
}
