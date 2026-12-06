package main

import (
	"flag"
	"io"
	"slices"
	"testing"
)

func TestParseFlagsInterspersed(t *testing.T) {
	cases := []struct {
		args    []string
		wantPos []string
		json    bool
		url     string
	}{
		{[]string{"x.dump", "--scratch", "u", "--json"}, []string{"x.dump"}, true, "u"},
		{[]string{"--json", "a", "b", "-scratch=v"}, []string{"a", "b"}, true, "v"},
		{[]string{"a", "--", "--json", "b"}, []string{"a", "--json", "b"}, false, ""},
		{[]string{}, nil, false, ""},
		{[]string{"advance", "20s", "--scratch", "t"}, []string{"advance", "20s"}, false, "t"},
	}
	for _, c := range cases {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		j := fs.Bool("json", false, "")
		u := fs.String("scratch", "", "")
		if err := parseFlags(fs, c.args); err != nil {
			t.Fatalf("%v: %v", c.args, err)
		}
		if !slices.Equal(fs.Args(), c.wantPos) && (len(fs.Args()) != 0 || len(c.wantPos) != 0) {
			t.Errorf("%v: positional %v, want %v", c.args, fs.Args(), c.wantPos)
		}
		if *j != c.json || *u != c.url {
			t.Errorf("%v: json=%v url=%q", c.args, *j, *u)
		}
	}
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if err := parseFlags(fs, []string{"a", "--unknown"}); err == nil {
		t.Fatal("unknown flag accepted")
	}
}

func TestPGEnvHidesPassword(t *testing.T) {
	dsn, env, err := pgEnv("postgres://app:s3cr%40t@db.example:5432/paymesh?sslmode=require")
	if err != nil {
		t.Fatal(err)
	}
	if dsn != "postgres://app@db.example:5432/paymesh?sslmode=require" {
		t.Fatalf("dsn %s", dsn)
	}
	if !slices.Contains(env, "PGPASSWORD=s3cr@t") {
		t.Fatal("password not passed through the environment")
	}
	if _, _, err := pgEnv("mysql://x"); err == nil {
		t.Fatal("non-postgres URL accepted")
	}
}
