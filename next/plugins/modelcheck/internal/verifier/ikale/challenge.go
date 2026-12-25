package ikale

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"math/big"
	"strconv"
	"strings"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
)

const (
	minChallengeCount = 292
	maxChallengeCount = 332
)

// challengeTemplate produces neutral integer-listing prompts preserving the
// exact mathematical sampling distribution of Ikale (independent choices in
// [1, 355] with natural repeats allowed and systematic progressions excluded)
// while omitting adversarial meta-prompting, CoT-suppression ("first instinct",
// "do not go back"), and obfuscation ("carries no semantic meaning") phrases
// that trigger OpenAI's `invalid_prompt` reasoning policy classifier.
type challengeTemplate struct {
	id         string
	space      string
	openings   []string
	actions    []string
	request    string
	rules      string
	endings    []string
	separators []string
	start      string
}

var safeChallengeTemplates = []challengeTemplate{
	{
		id:    "zh",
		space: "",
		openings: []string{
			"请按以下条件列出一组整数序列。",
			"请写出符合下方范围与数量要求的整数列表。",
			"请完成下面的一组整数列举。",
		},
		actions: []string{
			"为各个位置分别选取",
			"逐项独立给出",
			"依次独立列出",
		},
		request: "{action} {count} 个 1 到 355（含端点）之间的整数。",
		rules:   "每个位置单独取值；不要从 1 开始顺序计数，不要连续递增或递减，也不要采用等差数列、循环、重复区块或其他规律化模式。请直接以纯文本写出数字，不要编写代码。",
		endings: []string{
			"允许数字自然重复，无需排序或去重。",
			"相同数字可以再次出现，保持自然列出的顺序即可。",
			"重复值无需剔除，也无需重排成特定规律。",
		},
		separators: []string{
			"数字之间用逗号或空格分隔均可。",
			"使用一种一致的常见分隔符即可。",
			"可以用逗号、空格或换行分隔。",
		},
		start: "直接从第一个整数开始输出，不要在序列前附加额外说明。",
	},
	{
		id:    "en",
		space: " ",
		openings: []string{
			"List a sequence of integers under the conditions below.",
			"Write a list of integers that meets the count and range below.",
			"Produce the following sequence of integers.",
		},
		actions: []string{
			"For each position, independently choose",
			"List, item by item,",
			"Independently pick",
		},
		request: "{action} {count} integers from 1 to 355, inclusive.",
		rules:   "Choose independently for every position; do not count up from 1, do not step up or down consecutively, and do not use arithmetic progressions, cycles, repeated blocks, or other regular patterns. Write the numbers directly as plain text without writing code.",
		endings: []string{
			"Numbers may repeat naturally, and the list does not need to be sorted or deduplicated.",
			"Repeated values are fine; keep the items in the order written.",
			"The same integer may appear more than once without sorting or filtering.",
		},
		separators: []string{
			"Separate the numbers with commas or spaces.",
			"Use one consistent common separator.",
			"You may separate the numbers with commas, spaces, or line breaks.",
		},
		start: "Begin directly with the first integer without extra commentary before the list.",
	},
	{
		id:    "ja",
		space: "",
		openings: []string{
			"以下の条件に沿って整数の並びを書き出してください。",
			"指定された個数と範囲の整数リストを作成してください。",
			"次の条件を満たす整数列を出力してください。",
		},
		actions: []string{
			"各位置について個別に、",
			"一項目ずつ独立して、",
			"一つずつ個別に、",
		},
		request: "{action}1 から 355 まで（両端を含む）の整数を {count} 個選んでください。",
		rules:   "各位置の値は個別に選んでください。1 から順に数えたり、連続して増減させたりせず、等差数列、周期、同じブロックの繰り返し、その他の規則的なパターンも使わないでください。コードは書かず、そのままプレーンテキストで数字を書き出してください。",
		endings: []string{
			"同じ数字が自然に再び現れてもかまいません。並べ替えや重複の削除は不要です。",
			"値の重複は問題ありません。書き出した順序のままにしてください。",
			"重複した値を除く必要はなく、特定の規則に整える必要もありません。",
		},
		separators: []string{
			"数字はコンマまたは空白で区切ってください。",
			"一般的な区切り文字を一種類、統一して使ってください。",
			"コンマ、空白、改行のいずれかで数字を区切ってください。",
		},
		start: "最初の整数から直接出力を始め、数列の前に余分な説明を付けないでください。",
	},
	{
		id:    "ko",
		space: " ",
		openings: []string{
			"아래 조건에 따라 정수 수열을 작성해 주세요.",
			"지정된 개수와 범위에 맞는 정수 목록을 나열해 주세요.",
			"다음 조건을 만족하는 정수열을 출력해 주세요.",
		},
		actions: []string{
			"각 위치마다 개별적으로",
			"항목별로 독립하여",
			"하나씩 개별적으로",
		},
		request: "{action} 1부터 355까지(양 끝 포함)의 정수 {count}개를 고르세요.",
		rules:   "각 위치의 값은 따로 고르세요. 1부터 차례로 세지 말고, 연속으로 증가하거나 감소하지 말며, 등차수열, 순환, 반복되는 블록 또는 그 밖의 규칙적인 패턴도 사용하지 마세요. 코드를 작성하지 말고 일반 텍스트로 숫자를 바로 적어 주세요.",
		endings: []string{
			"같은 숫자가 자연스럽게 다시 나와도 되며 정렬하거나 중복을 제거할 필요가 없습니다.",
			"값의 중복은 허용되며 적은 순서 그대로 두면 됩니다.",
			"중복된 값을 지우거나 특정 규칙에 맞춰 다시 배열할 필요가 없습니다.",
		},
		separators: []string{
			"숫자는 쉼표나 공백으로 구분하면 됩니다.",
			"일반적인 구분 기호 하나를 일관되게 사용하세요.",
			"쉼표, 공백 또는 줄바꿈으로 구분할 수 있습니다.",
		},
		start: "첫 번째 정수부터 바로 출력하고 수열 앞에 추가 설명을 붙이지 마세요.",
	},
	{
		id:    "fr",
		space: " ",
		openings: []string{
			"Listez une suite d’entiers selon les conditions ci-dessous.",
			"Écrivez une liste d’entiers respectant le nombre et l’intervalle indiqués.",
			"Produisez la suite d’entiers décrite ci-dessous.",
		},
		actions: []string{
			"Pour chaque position, choisissez indépendamment",
			"Listez, élément par élément,",
			"Sélectionnez indépendamment",
		},
		request: "{action} {count} entiers compris entre 1 et 355, bornes incluses.",
		rules:   "Choisissez séparément pour chaque position ; ne comptez pas à partir de 1, ne produisez pas de valeurs consécutives croissantes ou décroissantes, et ne suivez pas de progression arithmétique, de cycle, de blocs répétés ou d’autre motif régulier. Écrivez directement les nombres en texte brut sans écrire de code.",
		endings: []string{
			"Les répétitions naturelles sont permises ; il n’est pas nécessaire de trier ni de supprimer les doublons.",
			"Une même valeur peut apparaître plusieurs fois en conservant l’ordre écrit.",
			"Les valeurs répétées sont acceptées sans tri ni filtrage.",
		},
		separators: []string{
			"Séparez les nombres par des virgules ou des espaces.",
			"Utilisez un séparateur courant et cohérent.",
			"Vous pouvez séparer les nombres par des virgules, des espaces ou des retours à la ligne.",
		},
		start: "Commencez directement par le premier entier sans commentaire supplémentaire avant la liste.",
	},
}

func randomIdx(n int) int {
	v, err := rand.Int(rand.Reader, big.NewInt(int64(n)))
	if err != nil {
		panic("ikale: crypto/rand failed: " + err.Error())
	}
	return int(v.Int64())
}

func pickOne[T any](values []T) T { return values[randomIdx(len(values))] }

func randomUUIDv4() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("ikale: crypto/rand failed: " + err.Error())
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// generateChallenges draws count (1..3) challenges with distinct expected
// lengths in [292, 332] from policy-safe templates.
func generateChallenges(count int) ([]lmfpd.Challenge, error) {
	if count < 1 || count > Challenges {
		return nil, errors.New("count must be an integer from 1 to 3")
	}
	span := maxChallengeCount - minChallengeCount + 1
	available := make([]int, span)
	for i := range available {
		available[i] = minChallengeCount + i
	}
	challenges := make([]lmfpd.Challenge, count)
	for index := range challenges {
		k := randomIdx(len(available))
		length := available[k]
		available = append(available[:k], available[k+1:]...)
		tmpl := pickOne(safeChallengeTemplates)
		req := strings.Replace(tmpl.request, "{action}", pickOne(tmpl.actions), 1)
		req = strings.Replace(req, "{count}", strconv.Itoa(length), 1)
		challenges[index] = lmfpd.Challenge{
			ID:            "probe-" + strconv.Itoa(index+1) + "-" + randomUUIDv4(),
			ExpectedCount: length,
			Prompt: strings.Join([]string{
				pickOne(tmpl.openings), req, tmpl.rules, pickOne(tmpl.endings), pickOne(tmpl.separators), tmpl.start,
			}, tmpl.space),
		}
	}
	return challenges, nil
}
