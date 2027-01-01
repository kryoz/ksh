package memory

import "fmt"

// The identifiers of the Gate rules. A metric counts them, so they are stable
// strings and not the message text.
const (
	RuleType              = "type"
	RuleKeyEmpty          = "key_empty"
	RuleKeyLong           = "key_long"
	RuleKeyShape          = "key_shape"
	RuleTitleRequired     = "title_required"
	RuleClaimRequired     = "claim_required"
	RuleClaimLong         = "claim_long"
	RuleImpactRequired    = "impact_required"
	RuleWhyRequired       = "why_required"
	RuleSourcesRequired   = "sources_required"
	RuleSourceEmpty       = "source_empty"
	RuleSourceMissing     = "source_missing"
	RuleSourceOutsideRoot = "source_outside_root"
	RuleProblemRequired   = "problem_required"
	RuleOutcomeRequired   = "outcome_required"
	RuleSecret            = "secret"
	RuleLanguage          = "language"
	RuleCJK               = "cjk"
	RuleSessionRef        = "session_ref"
)

// The texts of the Gate. They live in one file so a review screen and a tool
// answer say the same thing, and so a change of a wording is one edit.
//
// The texts are Russian on purpose: the memory is written in Russian, and a
// refusal in another language would push the model to switch.

// msgType refuses a type the harness does not know.
func msgType(value string) string {
	return fmt.Sprintf("Неизвестный тип %q. Допустимые типы: decision, convention, gotcha, attempt, pointer.", value)
}

// msgKeyEmpty refuses a proposal without a key.
func msgKeyEmpty() string {
	return "Ключ пуст. Ключ это ASCII-slug в kebab-case, например migrations-immutable."
}

// msgKeyLong refuses a key over the limit.
func msgKeyLong(length, limit int) string {
	return fmt.Sprintf("Ключ длиной %d символов, максимум %d. Сократите его.", length, limit)
}

// msgKeyShape refuses a key that is not an ASCII slug.
func msgKeyShape() string {
	return "Ключ пишется только латиницей в нижнем регистре: a-z, 0-9 и дефис, начиная с буквы или цифры."
}

// msgTitleRequired refuses a record without a title.
func msgTitleRequired() string {
	return "Заголовок обязателен: это то, что показывает поиск и что видит человек при ревью."
}

// msgClaimRequired refuses a record without a claim.
func msgClaimRequired() string {
	return "Поле claim обязательно: одно предложение о том, что есть на самом деле."
}

// msgClaimLong refuses a claim over the limit.
func msgClaimLong(length, limit int) string {
	return fmt.Sprintf("claim длиной %d символов, максимум %d. Это одно предложение, а не раздел документации.", length, limit)
}

// msgImpactRequired refuses a record that changes no action.
func msgImpactRequired() string {
	return "Поле impact обязательно: напишите, как изменятся действия будущего агента. " +
		"Если они не изменятся, запись не нужна."
}

// msgWhyRequired refuses a decision or a convention without its reason.
func msgWhyRequired(recordType string) string {
	return fmt.Sprintf("Для типа %s поле why обязательно: без причины следующая сессия нарушит правило, не зная об этом.", recordType)
}

// msgSourcesRequired refuses a record that must name its sources.
func msgSourcesRequired(recordType string) string {
	return fmt.Sprintf("Для типа %s обязательны sources: укажите пути, из которых сделан вывод.", recordType)
}

// msgSourceEmpty refuses a source without a path.
func msgSourceEmpty() string {
	return "У источника пустой path. Укажите путь относительно корня репозитория."
}

// msgSourceMissing refuses a source whose file is not on the disk.
func msgSourceMissing(path string) string {
	return fmt.Sprintf("Источник %q не найден на диске. Запись о файле, которого нет, это запись ни о чём.", path)
}

// msgProblemRequired refuses an attempt without what was tried.
func msgProblemRequired() string {
	return "Для типа attempt поле problem обязательно: что именно пробовали решить."
}

// msgOutcomeRequired refuses an attempt without a known outcome.
func msgOutcomeRequired(value string) string {
	return fmt.Sprintf("Поле outcome должно быть worked, failed или partial, получено %q.", value)
}

// msgSecret refuses a record that carries a credential.
func msgSecret(field, kind string) string {
	return fmt.Sprintf("Поле %s похоже на учётные данные: %s. Запись с секретом отклонена: "+
		"память читается каждый ход и попадает в git. Само значение в отказ не подставляется.", field, kind)
}

// msgLanguage refuses a field written in another language.
func msgLanguage(field string, share float64) string {
	return fmt.Sprintf("Поле %s написано не по-русски: доля кириллицы ниже %.0f%%. "+
		"Идентификаторы, пути и имена пакетов латиницей допустимы, текст записи нет.", field, share*100)
}

// msgCJK refuses a field that carries accidental CJK letters.
func msgCJK(field string) string {
	return fmt.Sprintf("Поле %s содержит случайные китайские, японские или корейские символы вне код-спанов. "+
		"Память пишется по-русски: уберите их и повторите запись.", field)
}

// msgSourceOutsideRoot refuses a source that is not a file of the project.
func msgSourceOutsideRoot(path string) string {
	return fmt.Sprintf("Источник %s вне корня проекта: путь задаётся относительно корня репозитория и не поднимается выше него.", path)
}

// msgSessionRef refuses a session_ref that is not
// "<database>.db#<session id>#<entry id>".
func msgSessionRef(ref string) string {
	return fmt.Sprintf("Ссылка на сессию %q не в виде \"<база>.db#<id сессии>#<id записи>\". Укажите базу, id сессии и id записи из recall.", ref)
}
