package analyze

import (
	"slices"
	"strings"
	"testing"
)

// wordForms are groups of word forms of one Russian word. A document written in
// one form has to be findable by a query in another, which is what the prefix
// terms of Query are for.
var wordForms = [][]string{
	{"миграция", "миграции", "миграцию", "миграциями"},
	{"кеш", "кеша", "кешу", "кешем"},
	{"запись", "записи", "записей", "записью"},
	{"файл", "файла", "файлу", "файлом"},
	{"память", "памяти", "памятью"},
	{"проект", "проекта", "проекту", "проектом"},
	{"ошибка", "ошибки", "ошибке", "ошибкой"},
	{"тест", "теста", "тесту", "тестом"},
	{"сборка", "сборки", "сборке", "сборкой"},
	{"настройка", "настройки", "настройке", "настройкой"},
	{"поле", "поля", "полю", "полем"},
	{"запрос", "запроса", "запросу", "запросом"},
	{"ответ", "ответа", "ответу", "ответом"},
	// время/времени is absent on purpose: Snowball gives them different stems,
	// which is the ceiling the design doc lists as an open question.
	{"строка", "строки", "строке", "строкой"},
	{"функция", "функции", "функцией"},
	{"код", "кода", "коду", "кодом"},
	{"агент", "агента", "агенту", "агентом"},
	{"инструмент", "инструмента", "инструменту", "инструментом"},
	{"хук", "хука", "хуку", "хуком"},
	{"индекс", "индекса", "индексу", "индексом"},
	{"поиск", "поиска", "поиску", "поиском"},
	{"сессия", "сессии", "сессией"},
	{"коммит", "коммита", "коммиту", "коммитом"},
	{"ветка", "ветки", "ветке", "веткой"},
	{"телефон", "телефона", "телефону", "телефоном"},
	{"ключ", "ключа", "ключу", "ключом"},
	{"поток", "потока", "потоку", "потоком"},
}

// TestWordFormsMatchEachOther is the acceptance criterion of the pipeline: a
// document indexed in one word form is found by a query in another. It checks
// the match the way FTS5 makes it, a query prefix term against a stored term.
func TestWordFormsMatchEachOther(t *testing.T) {
	for _, group := range wordForms {
		for _, form := range group {
			doc := Tokens(form)
			for _, query := range group {
				if !matches(doc, Tokens(query)) {
					t.Errorf("document %q is not found by query %q: %v vs %v", form, query, doc, Tokens(query))
				}
			}
		}
	}
}

func TestUnrelatedWordsDoNotMatch(t *testing.T) {
	pairs := [][2]string{
		{"миграция", "телефон"},
		{"сборка", "ключ"},
		{"ошибка", "память"},
	}
	for _, pair := range pairs {
		if matches(Tokens(pair[0]), Tokens(pair[1])) {
			t.Errorf("%q matches %q", pair[0], pair[1])
		}
	}
}

func TestCyrillicWordIsStemmed(t *testing.T) {
	terms := Tokens("миграцию")
	stemmed := false
	for _, term := range terms {
		if term != "миграцию" {
			stemmed = true
		}
	}
	if !stemmed {
		t.Fatalf("Tokens(%q) = %v, want a stem next to the word itself", "миграцию", terms)
	}
}

func TestLatinIdentifiersAreNotStemmed(t *testing.T) {
	terms := Tokens("migrations")
	if !slices.Contains(terms, "migrations") {
		t.Fatalf("Tokens(%q) = %v, want the word verbatim", "migrations", terms)
	}
}

func TestCompoundIdentifiersAreIndexedWholeAndInParts(t *testing.T) {
	cases := map[string][]string{
		"get_user_id":   {"get_user_id", "get", "user", "id"},
		"get-user-id":   {"get-user-id", "get", "user", "id"},
		"getUserById":   {"getuserbyid", "get", "user", "by", "id"},
		"HTTPServer":    {"httpserver", "http", "server"},
		"db/migrations": {"db/migrations", "db", "migrations"},
	}
	for text, want := range cases {
		got := Tokens(text)
		for _, term := range want {
			if !slices.Contains(got, term) {
				t.Errorf("Tokens(%q) = %v, want it to hold %q", text, got, term)
			}
		}
	}
}

func TestFoldMapsYoToE(t *testing.T) {
	if got := Fold("Учёт Ёлка"); got != "учет елка" {
		t.Fatalf("Fold = %q", got)
	}
}

func TestQueryMakesOnePrefixTermPerToken(t *testing.T) {
	text := "миграции"
	got := Query(text)

	terms := Tokens(text)
	if count := strings.Count(got, " OR ") + 1; count != len(terms) {
		t.Fatalf("Query(%q) = %q, want %d terms", text, got, len(terms))
	}
	for _, part := range strings.Split(got, " OR ") {
		if !strings.HasPrefix(part, `"`) || !strings.HasSuffix(part, `"*`) {
			t.Errorf("Query(%q) holds %q, want a quoted prefix term", text, part)
		}
	}
	if Query("   ") != "" {
		t.Fatalf("Query of an empty text = %q, want empty", Query("   "))
	}
}

func TestQueryQuotesASeparatorBearingTerm(t *testing.T) {
	got := Query("db/migrations")
	if !strings.Contains(got, `"db/migrations"*`) {
		t.Fatalf("Query = %q, want the path quoted as one term", got)
	}
}

// matches reports what FTS5 does with a query against a document: every query
// term is a prefix term, so it matches a stored term that starts with it.
func matches(doc, query []string) bool {
	for _, term := range query {
		for _, stored := range doc {
			if strings.HasPrefix(stored, term) {
				return true
			}
		}
	}

	return false
}
