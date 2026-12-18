// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) 2026 ElcanoTek, Inc.

package i18n

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestRequestPreference(t *testing.T) {
	for _, tc := range []struct {
		name, path, cookie, accept, want string
		explicit                         bool
	}{
		{"query wins", "/?lang=es-MX", "elcano_language=pt", "en", "es", true},
		{"cookie wins", "/?lang=sv", "elcano_language=pt-PT", "es", "pt", false},
		{"weighted browser", "/", "", "sv,pt;q=0.6,es;q=0.9", "es", false},
		{"unsupported browser", "/", "", "sv,xx;q=0.9", "en", false},
		{"zero and invalid quality", "/", "", "es;q=0,pt;q=NaN,en;q=0.5", "en", false},
		{"malformed cookie", "/", "elcano_language=unsupported", "pt-BR", "pt", false},
		{"explicit English", "/?lang=en", "elcano_language=es", "pt", "en", true},
		{"german query", "/?lang=de-DE", "", "en", "de", true},
		{"french browser", "/", "", "fr-CA,en;q=0.5", "fr", false},
		{"italian cookie", "/", "elcano_language=it-IT", "en", "it", false},
		{"hindi query", "/?lang=hi-IN", "", "en", "hi", true},
		{"bengali browser", "/", "", "bn-BD,en;q=0.5", "bn", false},
		{"ukrainian cookie", "/", "elcano_language=uk-UA", "en", "uk", false},
		{"chinese query", "/?lang=zh-CN", "", "en", "zh", true},
		{"japanese browser", "/", "", "ja-JP,en;q=0.5", "ja", false},
		{"korean cookie", "/", "elcano_language=ko-KR", "en", "ko", false},
		{"russian query", "/?lang=ru-RU", "", "en", "ru", true},
		{"arabic browser", "/", "", "ar-SA,en;q=0.5", "ar", false},
		{"hebrew cookie", "/", "elcano_language=he-IL", "en", "he", false},
		{"legacy hebrew query", "/?lang=iw-IL", "", "en", "he", true},
		{"legacy hebrew browser", "/", "", "iw,en;q=0.5", "he", false},
		{"polish query", "/?lang=pl-PL", "", "en", "pl", true},
		{"dutch browser", "/", "", "nl-NL,en;q=0.5", "nl", false},
		{"turkish cookie", "/", "elcano_language=tr-TR", "en", "tr", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", tc.path, nil)
			r.Header.Set("Cookie", tc.cookie)
			r.Header.Set("Accept-Language", tc.accept)
			got := FromRequest(r)
			if got.Language != tc.want || got.Explicit != tc.explicit {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestTranslationDataAndNavigation(t *testing.T) {
	locale := Locale{Language: "es", Explicit: true}
	if got := locale.T("Loading {0}", "{0}</script>"); got != "Cargando {0}</script>" {
		t.Fatal(got)
	}
	if got := locale.T("Customer authored {0}", "text"); got != "Customer authored text" {
		t.Fatal(got)
	}
	if got := locale.URL("/admin?workspace=2#review"); got != "/admin?workspace=2&lang=es#review" {
		t.Fatal(got)
	}
	for _, href := range []string{"https://customer.example/a?x=1", "//customer.example/a"} {
		if locale.URL(href) != href {
			t.Fatal("changed foreign URL")
		}
	}
	if got := (Locale{Language: "pt"}).URL("/admin?x=1"); got != "/admin?x=1" {
		t.Fatal(got)
	}
	var boot struct {
		Language string
		Messages map[string]string
	}
	if err := json.Unmarshal([]byte(locale.Bootstrap()), &boot); err != nil {
		t.Fatal(err)
	}
	if boot.Language != "es" || boot.Messages["Client pages"] != "Páginas de clientes" { //nolint:misspell // This assertion checks Spanish interface copy.
		t.Fatal("wrong bootstrap language")
	}
	if strings.Contains(locale.Bootstrap(), "</script>") {
		t.Fatal("unsafe JSON island")
	}
}

func TestNavigationPreservesUnrelatedQueryBytes(t *testing.T) {
	for _, tc := range []struct{ name, input, want string }{
		{"semicolon", "/admin?q=alpha;beta", "/admin?q=alpha;beta&lang=pt"},
		{"opaque values", "/admin?q=%zz%&amount=100%done&space=a%20b&plus=a+b&state=A%2bB%2fC%3d", "/admin?q=%zz%&amount=100%done&space=a%20b&plus=a+b&state=A%2bB%2fC%3d&lang=pt"},
		{"duplicates", "/admin?filter=one&filter=two&l%61ng=en&%6cang=es&lang=fr&LANG=keep", "/admin?filter=one&filter=two&LANG=keep&lang=pt"},
		{"empty fields and malformed key", "/admin?&flag&&%zz=keep&lang=es&", "/admin?&flag&&%zz=keep&&lang=pt"},
		{"trailing empty field", "/admin?lang=es&", "/admin?&lang=pt"},
		{"owned empty key", "/admin?lang&lang=&x=1", "/admin?x=1&lang=pt"},
		{"encoded path and fragment", "/admin/a%2fb?lang=es&q=one;two#saved%2fview", "/admin/a%2fb?q=one;two&lang=pt#saved%2fview"},
		{"empty query", "/admin?", "/admin?lang=pt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			locale := Locale{Language: "pt-BR", Explicit: true}
			if got := locale.URL(tc.input); got != tc.want {
				t.Fatalf("URL(%q) = %q, want %q", tc.input, got, tc.want)
			}
			if got := locale.URL(tc.want); got != tc.want {
				t.Fatalf("repeated language navigation changed unrelated fields: %q", got)
			}
		})
	}
}

func TestStaticServerMessagesHaveTranslations(t *testing.T) {
	err := filepath.WalkDir("..", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, parseErr := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if parseErr != nil {
			return parseErr
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (selector.Sel.Name != "T" && selector.Sel.Name != "Source") {
				return true
			}
			literal, ok := call.Args[0].(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			source, err := strconv.Unquote(literal.Value)
			if err != nil {
				t.Fatal(err)
			}
			for _, language := range []string{"es", "pt", "de", "fr", "it", "hi", "bn", "uk", "zh", "ja", "ko", "ru", "ar", "he", "pl", "nl", "tr"} {
				if _, exists := catalogs[language][source]; !exists {
					t.Errorf("%s: %s missing %q", path, language, source)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDisplayLocaleDoesNotChangeAuthenticationURL(t *testing.T) {
	original := httptest.NewRequest("GET", "/auth/callback?code=one-time&state=opaque", nil)
	display := WithDisplayLocale(original, Locale{Language: "pt", Explicit: true, Location: "/auth/login?next=%2Fadmin"})
	if original.URL.String() != display.URL.String() || FromRequest(original).Language != "en" {
		t.Fatal("display preference changed the original authentication request")
	}
	if locale := FromRequest(display); locale.Language != "pt" || locale.Location != "/auth/login?next=%2Fadmin" {
		t.Fatal("display preference was lost")
	}
}

func TestDir(t *testing.T) {
	for _, tc := range []struct{ lang, want string }{
		{"ar", "rtl"},
		{"ar-EG", "rtl"},
		{"he", "rtl"},
		{"he-IL", "rtl"},
		{"iw", "rtl"},
		{"iw-IL", "rtl"},
		{"ru", "ltr"},
		{"pl", "ltr"},
		{"nl", "ltr"},
		{"tr", "ltr"},
		{"en", "ltr"},
		{"es", "ltr"},
		{"", "ltr"},
		{"sv", "ltr"},
	} {
		if got := Dir(tc.lang); got != tc.want {
			t.Errorf("Dir(%q) = %q, want %q", tc.lang, got, tc.want)
		}
		if got := (Locale{Language: tc.lang}).Dir(); got != tc.want {
			t.Errorf("Locale{%q}.Dir() = %q, want %q", tc.lang, got, tc.want)
		}
	}
}
