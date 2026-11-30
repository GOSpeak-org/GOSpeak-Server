package genprotocol

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"sort"
	"strconv"
	"strings"

	"GOSpeak/internal/protocol"
)

type eventEntry struct {
	Name       string
	Dir        string
	Ack        bool
	Payload    string
	AckData    string
	AckError   string
	AckErrorIn string
}

type structDef struct {
	Name   string
	Fields []tsField
}

type tsField struct {
	Name     string
	Type     string
	Optional bool
	Doc      string
}

// Generate 解析 pkgDir 下的 Go 源码，返回 文件名→内容。
// 不执行任何代码，仅静态解析：字符串常量、Catalog 复合字面量、struct 定义。
func Generate(pkgDir string) (map[string]string, error) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, pkgDir, nil, parser.ParseComments)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", pkgDir, err)
	}
	g := &gen{fset: fset, consts: map[string]string{}, structs: map[string]*structDef{}, goNameByWire: map[string]string{}}
	// 三阶段：先收集常量并登记全部 struct 名（Catalog 条目引用跨文件常量，
	// struct 字段可能引用其他文件里的 struct，如 ack_results.go → payloads.go），
	// 再解析 struct 字段，最后解析 Catalog；每阶段都遍历全部文件，结果与文件顺序无关。
	for _, phase := range []parsePhase{phaseCollect, phaseStructFields, phaseCatalog} {
		for _, pkg := range pkgs {
			for _, file := range pkg.Files {
				g.walkFile(file, phase)
			}
		}
	}
	for constName, value := range g.consts {
		if strings.HasPrefix(constName, "Event") {
			g.goNameByWire[value] = constName
		}
	}
	if len(g.catalog) == 0 {
		return nil, fmt.Errorf("no Catalog var found in %s", pkgDir)
	}
	if err := g.validate(); err != nil {
		return nil, err
	}
	return map[string]string{
		"events.ts":   g.emitEvents(),
		"payloads.ts": g.emitPayloads(),
		"envelope.ts": g.emitEnvelope(),
	}, nil
}

type gen struct {
	fset    *token.FileSet
	consts  map[string]string
	structs map[string]*structDef
	catalog []eventEntry
	// goNameByWire：wire 事件名 → Go 常量名（EventXxx），供 EVENTS 键名生成
	goNameByWire map[string]string
}

type parsePhase int

const (
	// phaseCollect 收集字符串常量并登记 struct 名（不解析字段）。
	phaseCollect parsePhase = iota
	// phaseStructFields 解析 struct 字段；此时全部 struct 名已登记，跨文件引用可解析。
	phaseStructFields
	// phaseCatalog 解析 Catalog 复合字面量。
	phaseCatalog
)

func (g *gen) walkFile(file *ast.File, phase parsePhase) {
	for _, decl := range file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gd.Specs {
			g.genSpec(spec, phase)
		}
	}
}

func (g *gen) genSpec(spec ast.Spec, phase parsePhase) {
	switch s := spec.(type) {
	case *ast.ValueSpec:
		// 字符串常量收集（事件名 + Direction 等，统一供 Ident 解析）
		for i, name := range s.Names {
			if i >= len(s.Values) {
				continue
			}
			if lit, ok := constString(s.Values[i]); ok {
				g.consts[name.Name] = lit
			}
		}
		// Catalog 变量：var Catalog = []Event{...}（仅在 catalog 阶段解析）
		for i, name := range s.Names {
			if name.Name != "Catalog" || i >= len(s.Values) || phase != phaseCatalog {
				continue
			}
			cl, ok := s.Values[i].(*ast.CompositeLit)
			if !ok {
				continue
			}
			g.parseCatalog(cl)
		}
	case *ast.TypeSpec:
		st, ok := s.Type.(*ast.StructType)
		if !ok {
			return
		}
		switch phase {
		case phaseCollect:
			// 先只登记名字：字段类型可能引用其他文件中的 struct，
			// 先登记全部名字再解析字段，产物才与文件遍历顺序无关。
			g.structs[s.Name.Name] = &structDef{Name: s.Name.Name}
		case phaseStructFields:
			def := g.structs[s.Name.Name]
			if def == nil {
				def = &structDef{Name: s.Name.Name}
				g.structs[s.Name.Name] = def
			}
			for _, field := range st.Fields.List {
				def.Fields = append(def.Fields, g.field(field)...)
			}
		}
	}
}

func (g *gen) parseCatalog(cl *ast.CompositeLit) {
	for _, elt := range cl.Elts {
		e, ok := elt.(*ast.CompositeLit)
		if !ok {
			continue
		}
		entry := eventEntry{}
		for _, kv := range e.Elts {
			p, ok := kv.(*ast.KeyValueExpr)
			if !ok {
				continue
			}
			keyIdent, ok := p.Key.(*ast.Ident)
			if !ok {
				continue
			}
			switch keyIdent.Name {
			case "Name", "Dir":
				v, err := g.strOrConst(p.Value)
				if err != nil {
					g.fail(p.Pos(), err)
				}
				if keyIdent.Name == "Name" {
					entry.Name = v
				} else {
					entry.Dir = v
				}
			case "Ack":
				id, ok := p.Value.(*ast.Ident)
				if !ok {
					g.fail(p.Pos(), fmt.Errorf("Ack must be bool literal"))
				}
				entry.Ack = id.Name == "true"
			case "Payload", "AckData", "AckError":
				v, ok := constString(p.Value)
				if !ok {
					g.fail(p.Pos(), fmt.Errorf("%s must be a string literal naming a struct", keyIdent.Name))
				}
				switch keyIdent.Name {
				case "Payload":
					entry.Payload = v
				case "AckData":
					entry.AckData = v
				default:
					entry.AckError = v
				}
			case "AckErrorIn":
				// 失败通道：帧级 error（AckErrorInEnvelope）或 data.error（AckErrorInData）。
				v, err := g.strOrConst(p.Value)
				if err != nil {
					g.fail(p.Pos(), err)
				}
				entry.AckErrorIn = v
			}
		}
		g.catalog = append(g.catalog, entry)
	}
}

// fail 以编译期错误的形式终止生成（零静默兜底：协议错误不允许被吞掉）。
func (g *gen) fail(pos token.Pos, err error) {
	panic(fmt.Sprintf("%s: %v", g.fset.Position(pos), err))
}

func constString(expr ast.Expr) (string, bool) {
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	v, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	return v, true
}

// strOrConst 解析字符串字面量或同包常量标识符。
func (g *gen) strOrConst(expr ast.Expr) (string, error) {
	if v, ok := constString(expr); ok {
		return v, nil
	}
	if id, ok := expr.(*ast.Ident); ok {
		if v, ok := g.consts[id.Name]; ok {
			return v, nil
		}
		return "", fmt.Errorf("unresolved identifier %s", id.Name)
	}
	return "", fmt.Errorf("unsupported expression %T", expr)
}

// field 映射一个 struct 字段；嵌入字段报错（P1 的 DTO 均无嵌入）。
func (g *gen) field(f *ast.Field) []tsField {
	if len(f.Names) == 0 {
		g.fail(f.Pos(), fmt.Errorf("embedded fields not supported in protocol payload structs"))
	}
	jsonName, omit, ok := jsonTag(f.Tag)
	if !ok || jsonName == "-" {
		return nil
	}
	typ, err := g.tsType(f.Type)
	if err != nil {
		g.fail(f.Pos(), fmt.Errorf("field %s: %w", f.Names[0].Name, err))
	}
	return []tsField{{
		Name:     jsonName,
		Type:     typ,
		Optional: omit || isPointer(f.Type),
		Doc:      strings.TrimSpace(f.Doc.Text()),
	}}
}

func jsonTag(tag ast.Expr) (name string, omit bool, ok bool) {
	lit, ok := tag.(*ast.BasicLit)
	if !ok || lit == nil {
		return "", false, false
	}
	v, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false, false
	}
	if !strings.HasPrefix(v, `json:"`) {
		return "", false, false
	}
	parts := strings.Split(strings.TrimPrefix(v, `json:"`), `"`)
	opts := strings.Split(parts[0], ",")
	name = opts[0]
	for _, o := range opts[1:] {
		if o == "omitempty" {
			omit = true
		}
	}
	return name, omit, name != ""
}

func isPointer(t ast.Expr) bool {
	_, ok := t.(*ast.StarExpr)
	return ok
}

var errUnsupported = fmt.Errorf("unsupported type")

// tsType 递归映射 Go 类型 → TS。
func (g *gen) tsType(expr ast.Expr) (string, error) {
	switch t := expr.(type) {
	case *ast.Ident:
		switch t.Name {
		case "string":
			return "string", nil
		case "bool":
			return "boolean", nil
		case "int", "int8", "int16", "int32", "int64",
			"uint", "uint8", "uint16", "uint32", "uint64",
			"float32", "float64":
			return "number", nil
		case "any":
			return "unknown", nil
		default:
			if _, ok := g.structs[t.Name]; ok {
				return t.Name, nil
			}
			return "", fmt.Errorf("%w: unknown ident %s", errUnsupported, t.Name)
		}
	case *ast.StarExpr:
		return g.tsType(t.X)
	case *ast.ArrayType:
		inner, err := g.tsType(t.Elt)
		if err != nil {
			return "", err
		}
		return inner + "[]", nil
	case *ast.MapType:
		key, err := g.tsType(t.Key)
		if err != nil {
			return "", err
		}
		if key != "string" {
			return "", fmt.Errorf("%w: map key must be string", errUnsupported)
		}
		val, err := g.tsType(t.Value)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Record<string, %s>", val), nil
	case *ast.SelectorExpr: // json.RawMessage / time.Time 等
		if id, ok := t.X.(*ast.Ident); ok && id.Name == "json" && t.Sel.Name == "RawMessage" {
			return "unknown", nil
		}
		if id, ok := t.X.(*ast.Ident); ok && id.Name == "time" && t.Sel.Name == "Time" {
			return "string", nil
		}
		return "", fmt.Errorf("%w: selector %s.%s", errUnsupported, t.X, t.Sel)
	case *ast.InterfaceType:
		return "unknown", nil
	default:
		return "", fmt.Errorf("%w: %T", errUnsupported, expr)
	}
}

func (g *gen) validate() error {
	names := map[string]bool{}
	for _, e := range g.catalog {
		if e.Name == "" || names[e.Name] {
			return fmt.Errorf("catalog entry empty/duplicate name: %q", e.Name)
		}
		names[e.Name] = true
		switch e.Dir {
		case "c2s", "s2c", "both", "internal":
		default:
			return fmt.Errorf("event %s: invalid dir %q", e.Name, e.Dir)
		}
		if e.Payload != "" {
			if _, ok := g.structs[e.Payload]; !ok {
				return fmt.Errorf("event %s: payload struct %q not found in package", e.Name, e.Payload)
			}
		}
		if err := g.validateAck(e); err != nil {
			return err
		}
	}
	return nil
}

// validateAck 校验 ACK 结果两态：Ack=true 必须声明失败载荷与通道，
// Ack=false 不得声明任何 ACK 结果字段；AckData 允许 ""（无 data）或基础类型。
func (g *gen) validateAck(e eventEntry) error {
	if !e.Ack {
		if e.AckData != "" || e.AckError != "" || e.AckErrorIn != "" {
			return fmt.Errorf("event %s: ack result declared but Ack=false", e.Name)
		}
		return nil
	}
	if e.AckError == "" || e.AckErrorIn == "" {
		return fmt.Errorf("event %s: Ack=true must declare AckError and AckErrorIn", e.Name)
	}
	if e.AckErrorIn != "data" && e.AckErrorIn != "error" {
		return fmt.Errorf("event %s: invalid AckErrorIn %q", e.Name, e.AckErrorIn)
	}
	if _, ok := g.structs[e.AckError]; !ok {
		return fmt.Errorf("event %s: ack error struct %q not found in package", e.Name, e.AckError)
	}
	if e.AckData != "" {
		if _, ok := g.structs[e.AckData]; !ok && !protocol.IsAckBaseType(e.AckData) {
			return fmt.Errorf("event %s: ack data %q is neither a struct nor a base type", e.Name, e.AckData)
		}
	}
	return nil
}

func (g *gen) wireEvents() []eventEntry {
	var out []eventEntry
	for _, e := range g.catalog {
		if e.Dir != "internal" {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// goEventName 返回 wire 事件名对应的 Go 常量名；缺失即目录非法。
func (g *gen) goEventName(wire string) string {
	name, ok := g.goNameByWire[wire]
	if !ok {
		g.failNoPos(fmt.Errorf("event %q has no Event* constant in package", wire))
	}
	return name
}

func (g *gen) failNoPos(err error) {
	panic(err.Error())
}

// tsEventsKey 生成 EVENTS 键名：EventRoomJoinSFU → ROOM_JOIN_SFU。
func tsEventsKey(goConst string) string {
	name := strings.TrimPrefix(goConst, "Event")
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'A' && c <= 'Z' && i > 0 {
			prev := name[i-1]
			if (prev >= 'a' && prev <= 'z') || (prev >= '0' && prev <= '9') {
				b.WriteByte('_')
			} else if prev >= 'A' && prev <= 'Z' && i+1 < len(name) {
				if next := name[i+1]; next >= 'a' && next <= 'z' {
					b.WriteByte('_')
				}
			}
		}
		b.WriteByte(c)
	}
	return strings.ToUpper(b.String())
}

const generatedHeader = "// GENERATED — 手改无效，跑 go run ./cmd/gen-protocol -out <dir>\n"

func (g *gen) emitEvents() string {
	var b bytes.Buffer
	b.WriteString(generatedHeader)
	b.WriteString("// WS 事件协议常量：来源 app/server/internal/protocol/events.go Catalog\n")
	b.WriteString("export const EVENTS = {\n")
	for _, e := range g.wireEvents() {
		fmt.Fprintf(&b, "\t%s: %q,\n", tsEventsKey(g.goEventName(e.Name)), e.Name)
	}
	b.WriteString("} as const;\n\n")
	b.WriteString("export type EventName = keyof typeof EVENTS;\n")
	b.WriteString(`export type EventDirection = "c2s" | "s2c" | "both";

`)
	b.WriteString("export const EVENT_META = {\n")
	for _, e := range g.wireEvents() {
		fmt.Fprintf(&b, "\t%s: { dir: %q, ack: %t },\n", tsEventsKey(g.goEventName(e.Name)), e.Dir, e.Ack)
	}
	b.WriteString("} as const satisfies Record<EventName, { dir: EventDirection; ack: boolean }>;\n")
	return b.String()
}

func (g *gen) emitPayloads() string {
	var b bytes.Buffer
	b.WriteString(generatedHeader)
	b.WriteString("// WS 事件 payload / ACK 结果类型：来源 app/server/internal/protocol/{payloads,ack_results}.go\n")
	// 只输出 wire 事件引用的 payload 与 ACK 结果 struct（含嵌套依赖）；
	// Internal 事件的 payload 与基础类型（AckData="string" 等）不产出 TS。
	referenced := map[string]bool{}
	var collect func(name string)
	collect = func(name string) {
		def, ok := g.structs[name]
		if !ok || referenced[name] {
			return
		}
		referenced[name] = true
		for _, f := range def.Fields {
			// 字段类型里的自定义 struct 引用递归收集
			for cand := range g.structs {
				if strings.Contains(f.Type, cand) {
					collect(cand)
				}
			}
		}
	}
	for _, e := range g.wireEvents() {
		if e.Payload != "" {
			collect(e.Payload)
		}
		// ACK 结果两态：成功 data（struct 时）与失败载荷都要进入产物。
		if e.AckData != "" {
			collect(e.AckData)
		}
		if e.AckError != "" {
			collect(e.AckError)
		}
	}
	names := make([]string, 0, len(referenced))
	for n := range referenced {
		names = append(names, n)
	}
	sort.Strings(names)
	// 接口之间以空行分隔，文件末尾不加空行——与 biome 格式化结果一致，
	// 否则 pre-commit 的 stage_fixed 会重写产物造成永久漂移。
	for i, n := range names {
		def := g.structs[n]
		if len(def.Fields) == 0 {
			continue
		}
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "export interface %s {\n", n)
		for _, f := range def.Fields {
			if f.Doc != "" {
				fmt.Fprintf(&b, "\t/** %s */\n", f.Doc)
			}
			opt := ""
			if f.Optional {
				opt = "?"
			}
			fmt.Fprintf(&b, "\t%s%s: %s;\n", f.Name, opt, f.Type)
		}
		b.WriteString("}\n")
	}
	return b.String()
}

func (g *gen) emitEnvelope() string {
	var b bytes.Buffer
	b.WriteString(generatedHeader)
	// ACK 结果 map 引用的 payload struct 在同目录 payloads.ts：显式 import type，
	// 保持 envelope.ts 可独立编译（模板里不含跨文件隐式引用）。
	if names := g.ackReferencedStructs(); len(names) > 0 {
		single := "import type { " + strings.Join(names, ", ") + " } from \"./payloads\";"
		if len(single) <= 80 {
			b.WriteString(single + "\n\n")
		} else {
			b.WriteString("import type {\n")
			for _, name := range names {
				fmt.Fprintf(&b, "\t%s,\n", name)
			}
			b.WriteString("} from \"./payloads\";\n\n")
		}
	}
	b.WriteString(`// ACK 信封约定（与 ws.ACK 对应）：成功 data 携带结果，失败按事件的 errorIn 走两条通道。
// emitAck 成功路径 resolve 的是 data 本身（非信封）。
export interface AckFrame<T = unknown> {
	id?: string;
	event: string;
	data?: T;
	error?: { code: number; message: string };
}

// ACK 成功结果（来源 internal/protocol Catalog 的 AckData）。
// 服务端把 handler 返回的 JSON 文本放进 ACK.data（wire 上是字符串），
// 客户端 emitAck 解析后得到这里的类型；undefined 表示成功 ACK 无业务 data。
export interface AckDataMap {
`)
	for _, e := range g.ackEvents() {
		dataType := "undefined"
		if e.AckData != "" {
			dataType = e.AckData
		}
		fmt.Fprintf(&b, "\t%q: %s;\n", e.Name, dataType)
	}
	b.WriteString("}\n\n")
	b.WriteString(`export type AckEventName = keyof AckDataMap;

// AckResult<E>：emitAck 成功 resolve 的值（具体类型，不再是 unknown）。
export type AckResult<E extends AckEventName = AckEventName> = AckDataMap[E];

// ACK 失败载荷（来源 Catalog 的 AckError）：
// errorIn = "data" 时为 data.error（room 族，无错误码）；
// errorIn = "error" 时为帧级 ACK.error（{code, message}）。
export interface AckFailureMap {
`)
	for _, e := range g.ackEvents() {
		fmt.Fprintf(&b, "\t%q: %s;\n", e.Name, e.AckError)
	}
	b.WriteString("}\n\n")
	b.WriteString(`export type AckFailure<E extends AckEventName = AckEventName> =
	AckFailureMap[E];

// 失败载荷所在通道，与 AckFailureMap 一一对应。
export const ACK_ERROR_IN = {
`)
	for _, e := range g.ackEvents() {
		fmt.Fprintf(&b, "\t%q: %q,\n", e.Name, e.AckErrorIn)
	}
	b.WriteString("} as const satisfies Record<AckEventName, \"data\" | \"error\">;\n\n")
	b.WriteString(`export type AckErrorIn<E extends AckEventName = AckEventName> =
	(typeof ACK_ERROR_IN)[E];

// AckWireData<E>：wire 上 ACK.data 的完整类型——成功结果，或 data 通道的失败载荷
// （仅 errorIn = "data" 的事件并入失败载荷；"error" 通道的失败不进 data）。
export type AckWireData<E extends AckEventName = AckEventName> =
	(typeof ACK_ERROR_IN)[E] extends "data"
		? AckResult<E> | AckFailure<E>
		: AckResult<E>;

// AckPayload<T>：emitAck 成功路径 resolve 的 data 类型（保留原有语义）。
export type AckPayload<T> = T;
`)
	return b.String()
}

// ackReferencedStructs 返回 ACK 结果 map 里引用的、定义在 payloads.ts 的 struct 名（排序去重）。
func (g *gen) ackReferencedStructs() []string {
	set := map[string]bool{}
	for _, e := range g.ackEvents() {
		if _, ok := g.structs[e.AckData]; ok {
			set[e.AckData] = true
		}
		if _, ok := g.structs[e.AckError]; ok {
			set[e.AckError] = true
		}
	}
	names := make([]string, 0, len(set))
	for name := range set {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ackEvents 返回需要 ACK 的 wire 事件（按事件名排序，保证产物稳定）。
func (g *gen) ackEvents() []eventEntry {
	var out []eventEntry
	for _, e := range g.wireEvents() {
		if e.Ack {
			out = append(out, e)
		}
	}
	return out
}
