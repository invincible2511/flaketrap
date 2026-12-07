// Package store is a fixture package for producing JUnit reports.
package store

type Store struct{ m map[string]string }

func New() *Store { return &Store{m: map[string]string{}} }

func (s *Store) Put(k, v string) { s.m[k] = v }

func (s *Store) Get(k string) (string, bool) {
	v, ok := s.m[k]
	return v, ok
}
