package js

import (
	"fmt"
	"sort"
	"strings"
	"sync/atomic"

	"browser/js/syntax"
)

// Opcodes. Each instruction is an opcode followed by a fixed number of
// int32 operands (see opInfo).
//
// All opcodes handled by vm.run1's fast switch are grouped contiguously at
// 0..numFastOps-1 so the dispatch jump table stays compact and hot handlers
// pack tightly in L1i. Cold opcodes (runSlow only) follow at opNop..numOps-1.
const (
	// --- Fast-path opcodes (handled in vm.run1) ---
	opPop int32 = iota
	opDup
	opUndef
	opNull
	opTrue
	opFalse
	opInt   // imm
	opConst // k

	opGetLocal  // r
	opSetLocal  // r (keeps value)
	opPutLocal  // r (pops)
	opGetArg    // i
	opPutArg    // i
	opGetEnv    // depth slot
	opPutEnv    // depth slot
	opGetEnvChk // depth slot nameK
	opGetGlobal // nameK ic
	opPutGlobal // nameK strict ic
	opThis

	opGetProp         // nameK ic
	opGetMethod       // nameK ic   obj -> fn obj
	opPutProp         // nameK ic   obj v -> v
	opGetElem         // obj key -> v
	opPutElem         // obj key v -> v
	opDefineFieldName // nameK ic  obj v -> obj

	opCall // argc
	opNew  // argc
	opReturn
	opNewObject // n: expected property count (slots presizing)
	opArrayLit  // n : v1..vn -> array (literal without holes or spreads, 1 <= n <= maxArrayLit)
	opArrayPush // arr v -> arr
	opClosure   // funcK

	opAdd
	opSub
	opMul
	opDiv
	opMod
	opNeg
	opBitNot
	opBitAnd
	opBitOr
	opBitXor
	opShl
	opSar
	opShr
	opNot
	opInc
	opDec
	opTypeof

	opEq
	opNe
	opSeq
	opSne
	opLt // opLt..opGe must stay contiguous in the same order as opFLtJumpF..opFGeJumpF
	opGt
	opLe
	opGe

	opJump            // t
	opJumpIfFalse     // t
	opJumpIfTrue      // t
	opJumpIfFalseKeep // t
	opJumpIfTrueKeep  // t
	opSwitchScan      // r t : -> ; switch dispatch over locals[r] with switches[t] (vm_switch.go)
	opCaseJump        // r t : v -> ; jump to t if v === locals[r] (switch case test)
	opIterStep        // r doneT : -> value (or jump)

	// Superinstructions. The peephole pass (fuse) overwrites the opcode of
	// the first instruction of a common sequence; the operands and subsequent
	// instructions stay in place, so code that jumps into the sequence, or a
	// fused handler that falls back (by running the first opcode), runs the
	// original sequence. opInfo gives them the first op's operand count so
	// linear walks still see every subsequent instruction.
	opFThisGetProp       // [this][getprop k ic]
	opFArgGetProp        // [getarg i][getprop k ic]
	opFLocalGetProp      // [getlocal r][getprop k ic]
	opFLocalLocal        // [getlocal a][getlocal b]
	opFLocalInt          // [getlocal a][int n]
	opFArgLocal          // [getarg i][getlocal r]
	opFLocalArg          // [getlocal r][getarg i]
	opFArgArg            // [getarg i][getarg j]
	opFArgInt            // [getarg i][int n]
	opFPutLocalGetLocal  // [putlocal a][getlocal b]
	opFPutPropPop        // [putprop k ic][pop]
	opFLtJumpF           // [lt][jumpiffalse t]
	opFGtJumpF           // [gt][jumpiffalse t]
	opFLeJumpF           // [le][jumpiffalse t]
	opFGeJumpF           // [ge][jumpiffalse t]
	opFSeqJumpF          // [seq][jumpiffalse t]
	opFSneJumpF          // [sne][jumpiffalse t]
	opFSeqJumpT          // [seq][jumpiftrue t]
	opFSneJumpT          // [sne][jumpiftrue t]
	opFEnvJumpTK         // [getenv d i][jumpiftruekeep t] (lazy init: x || (x = ...))
	opFEnvBitXor         // [getenv d i][bitxor] (obfuscated constants: 0x3f8e493e ^ key)
	opFEnvChkBitXor      // [getenvchk d i k][bitxor]
	opFLocalGetElem      // [getlocal a][getlocal b][getelem]
	opFLocalLtLocalJumpF // [getlocal a][getlocal b][lt][jumpiffalse t]
	opFLocalLeLocalJumpF // [getlocal a][getlocal b][le][jumpiffalse t]
	opFLocalIntLtJumpF   // [getlocal a][int imm][lt][jumpiffalse t]
	opFIncLocal          // [getlocal r][inc][putlocal r]
	opFDecLocal          // [getlocal r][dec][putlocal r]

	// --- Cold/slow opcodes (handled in vm.runSlow) ---
	opNop
	opDup2
	opSwap
	opRot3 // a b c -> c a b
	opRot4 // a b c d -> d a b c
	opPick // n: push copy of stack[top-n]
	opEmpty

	opGetLocalChk // r nameK
	opPutLocalChk // r nameK (assignment; throws if uninitialized)
	opPutEnvChk   // depth slot nameK
	opPushScope   // descK
	opPopScope
	opCopyScope
	opPushWith

	opGetGlobalTypeof  // nameK
	opGetName          // nameK
	opPutName          // nameK strict
	opTypeofName       // nameK
	opDeleteName       // nameK
	opGetNameThis      // nameK : pushes fn this
	opDeclareGlobals   // k
	opInitGlobalLex    // nameK
	opDeclareEvalVar   // nameK
	opPutEvalFunc      // nameK
	opDeclareEvalFuncB // nameK : -> bool (Annex B.3.3.3 block function var, false if skipped)
	opPutEvalAnnexB    // nameK : v -> (Annex B.3.3.3 assignment to the eval's var binding)

	opGetElemMethod // obj key -> fn obj
	opDeleteProp    // nameK
	opDeleteElem
	opIn
	opPrivateIn      // pn obj -> bool
	opGetSuper       // key -> v
	opPutSuper       // key v -> v
	opGetSuperMethod // key -> fn this
	opGetPrivate     // obj pn -> v
	opPutPrivate     // obj pn v -> v
	opDefPrivate     // obj pn v -> obj  (field add)
	opAddPrivMethod  // obj pn fn kind -> obj  ... kind operand
	opNewPrivateName // nameK

	opNewArray     // n hint
	opArrayHole    // arr -> arr
	opArraySpread  // arr iterable -> arr
	opDefineField  // obj key v -> obj
	opDefineMethod // kind flags: obj key fn -> obj
	opCopyData     // obj src -> obj
	opCopyDataExcl // n: src k1..kn -> newobj
	opSetProtoLit  // obj v -> obj
	opToPropertyKey
	opRegExp      // k
	opTemplateObj // k

	opClass          // funcK flags : [heritage] -> ctor proto
	opSetHome        // fn home -> fn  (internal)
	opSetFuncName    // fn key -> fn
	opSetClassFields // ctor fieldsFn -> ctor
	opCallInit       // fn this -> (calls fn with this, discards result)

	opCallSpread // fn this arr -> v
	opNewSpread  // fn arr -> v
	opSuperCall  // argc
	opSuperCallSpread
	opSuperCallFwd  // default derived constructor
	opCallEval      // argc
	opReturnDerived // v thisv -> return
	opNewTarget
	opCallee
	opArguments
	opRestArgs // from
	opArgc

	opExp
	opPos
	opToNumeric
	opInstanceOf
	opToString
	opVoid

	opJumpIfNotNullishKeep // t  (keeps & jumps if not nullish, else pops)
	opJumpIfNullish        // t  (pops & jumps if nullish, else keeps)
	opJumpIfNotUndef       // t  (keeps & jumps if not undefined, else pops)
	opJumpIfEqInt          // r imm t : if locals[r] == imm jump

	opThrow
	opTryEnter // catchT
	opTryExit
	opThrowRef       // nameK
	opThrowConst     // nameK
	opThrowTypeError // msgK
	opCheckCoercible

	opGetIterator      // obj -> iter next
	opGetAsyncIterator // obj -> iter next
	opGetIteratorV     // obj -> iter next (plain arrays: virtual iterator, see virtIterTag)
	opIterClose        // r
	opIterCloseQuiet   // r
	opIterCallNext     // r : -> result
	opIterResult       // doneT : result -> value (or jump, popping)
	opDestructStep     // r : -> value (undefined when done); r+2 holds done flag
	opDestructRest     // r : -> array
	opDestructClose    // r : close if not done
	opForInStart       // obj -> enumerator
	opForInNext        // r doneT

	opInitialYield
	opYield          // value -> (suspend) -> received mode
	opYieldRaw       // innerResult -> (suspend) -> received mode
	opAwait          // value -> (suspend) -> received mode
	opResumeGen      // retT : received mode -> received (throws / jumps on return)
	opResumeAwait    // received mode -> received
	opDelegateCall   // r modeR : received -> innerResult   (r: iter, r+1: next)
	opDelegateCheck  // doneT : innerResult -> innerResult (not done) | value (jump)
	opAsyncGenResult // for async generator yield* unwrap: result -> value done(bool)

	opDebugger
	opCheckThisInit // v -> v
	opThrowSuperTwice
	opLoopHint
	opInitFields        // obj -> obj : run active function's field initializers
	opJumpIfNullishCall // t : [fn this] -> if fn nullish: [undefined] & jump
	opGetImport         // idx nameK : -> value (module import binding)
	opImportCall        // spec options -> promise
	opImportMeta        // -> import.meta object
	opResolveName       // nameK : -> ref (a resolved identifier reference)
	opGetRef            // nameK : ref -> ref value
	opPutRef            // nameK strict : ref v -> v
	opToPropertyKeyObj  // obj key -> obj key' (TypeError first if obj is nullish)
	opSwitchResume      // r t i : -> ; opSwitchScan from case i
	// AsyncIteratorClose of a for await loop (r: iterator registers):
	// opAsyncIterClose calls iterator.return() and pushes its result, or
	// jumps to t when there is nothing to await (no return method, already
	// closed); the result is then awaited and checked by opAsyncIterCheck.
	// The quiet variants serve throw completions: errors are dropped.
	opAsyncIterClose      // r t : -> result (or jump)
	opAsyncIterCloseQuiet // r t : -> result (or jump; errors jump too)
	opAsyncIterCheck      // result -> (TypeError if not an object)
	opResumeAwaitQuiet    // received mode -> (the awaited value or error is dropped)

	numOps
)

// numFastOps is the number of contiguous fast-path opcodes handled in vm.run1.
const numFastOps = opNop

type opDesc struct {
	name string
	n    int // operand count
}

var opInfo = [numOps]opDesc{
	opNop: {"nop", 0}, opPop: {"pop", 0}, opDup: {"dup", 0}, opDup2: {"dup2", 0}, opSwap: {"swap", 0},
	opRot3: {"rot3", 0}, opRot4: {"rot4", 0}, opPick: {"pick", 1},
	opUndef: {"undef", 0}, opNull: {"null", 0}, opTrue: {"true", 0}, opFalse: {"false", 0}, opEmpty: {"empty", 0},
	opInt: {"int", 1}, opConst: {"const", 1},
	opGetLocal: {"getlocal", 1}, opSetLocal: {"setlocal", 1}, opPutLocal: {"putlocal", 1},
	opGetLocalChk: {"getlocalchk", 2}, opPutLocalChk: {"putlocalchk", 2},
	opGetArg: {"getarg", 1}, opPutArg: {"putarg", 1},
	opGetEnv: {"getenv", 2}, opPutEnv: {"putenv", 2}, opGetEnvChk: {"getenvchk", 3}, opPutEnvChk: {"putenvchk", 3},
	opPushScope: {"pushscope", 1}, opPopScope: {"popscope", 0}, opCopyScope: {"copyscope", 0}, opPushWith: {"pushwith", 0},
	opGetGlobal: {"getglobal", 2}, opGetGlobalTypeof: {"getglobaltypeof", 1}, opPutGlobal: {"putglobal", 3},
	opGetName: {"getname", 1}, opPutName: {"putname", 2}, opTypeofName: {"typeofname", 1}, opDeleteName: {"deletename", 1},
	opGetNameThis: {"getnamethis", 1}, opDeclareGlobals: {"declareglobals", 1}, opInitGlobalLex: {"initgloballex", 1},
	opDeclareEvalVar: {"declareevalvar", 1}, opPutEvalFunc: {"putevalfunc", 1}, opDeclareEvalFuncB: {"declareevalfuncb", 1}, opPutEvalAnnexB: {"putevalannexb", 1},
	opGetProp: {"getprop", 2}, opPutProp: {"putprop", 2}, opGetElem: {"getelem", 0}, opPutElem: {"putelem", 0},
	opGetMethod: {"getmethod", 2}, opGetElemMethod: {"getelemmethod", 0}, opDeleteProp: {"deleteprop", 1},
	opDeleteElem: {"deleteelem", 0}, opIn: {"in", 0}, opPrivateIn: {"privatein", 0},
	opGetSuper: {"getsuper", 0}, opPutSuper: {"putsuper", 0}, opGetSuperMethod: {"getsupermethod", 0},
	opGetPrivate: {"getprivate", 0}, opPutPrivate: {"putprivate", 0}, opDefPrivate: {"defprivate", 0},
	opAddPrivMethod: {"addprivmethod", 1}, opNewPrivateName: {"newprivatename", 1},
	opNewObject: {"newobject", 1}, opNewArray: {"newarray", 1}, opArrayPush: {"arraypush", 0}, opArrayHole: {"arrayhole", 0},
	opArraySpread: {"arrayspread", 0}, opDefineField: {"definefield", 0}, opDefineFieldName: {"definefieldname", 2},
	opDefineMethod: {"definemethod", 2}, opCopyData: {"copydata", 0}, opCopyDataExcl: {"copydataexcl", 1},
	opSetProtoLit: {"setprotolit", 0}, opToPropertyKey: {"topropertykey", 0}, opRegExp: {"regexp", 1}, opTemplateObj: {"templateobj", 1},
	opClosure: {"closure", 1}, opClass: {"class", 2}, opSetHome: {"sethome", 0}, opSetFuncName: {"setfuncname", 0},
	opSetClassFields: {"setclassfields", 0}, opCallInit: {"callinit", 0},
	opCall: {"call", 1}, opCallSpread: {"callspread", 0}, opNew: {"new", 1}, opNewSpread: {"newspread", 0},
	opSuperCall: {"supercall", 1}, opSuperCallSpread: {"supercallspread", 0}, opSuperCallFwd: {"supercallfwd", 0},
	opCallEval: {"calleval", 1}, opReturn: {"return", 0}, opReturnDerived: {"returnderived", 0},
	opThis: {"this", 0}, opNewTarget: {"newtarget", 0}, opCallee: {"callee", 0}, opArguments: {"arguments", 0},
	opRestArgs: {"restargs", 1}, opArgc: {"argc", 0},
	opAdd: {"add", 0}, opSub: {"sub", 0}, opMul: {"mul", 0}, opDiv: {"div", 0}, opMod: {"mod", 0}, opExp: {"exp", 0},
	opNeg: {"neg", 0}, opPos: {"pos", 0}, opBitNot: {"bitnot", 0}, opBitAnd: {"bitand", 0}, opBitOr: {"bitor", 0},
	opBitXor: {"bitxor", 0}, opShl: {"shl", 0}, opSar: {"sar", 0}, opShr: {"shr", 0}, opNot: {"not", 0},
	opInc: {"inc", 0}, opDec: {"dec", 0}, opToNumeric: {"tonumeric", 0},
	opEq: {"eq", 0}, opNe: {"ne", 0}, opSeq: {"seq", 0}, opSne: {"sne", 0}, opLt: {"lt", 0}, opGt: {"gt", 0},
	opLe: {"le", 0}, opGe: {"ge", 0}, opInstanceOf: {"instanceof", 0}, opTypeof: {"typeof", 0}, opToString: {"tostring", 0},
	opVoid: {"void", 0},
	opJump: {"jump", 1}, opJumpIfFalse: {"jumpiffalse", 1}, opJumpIfTrue: {"jumpiftrue", 1},
	opJumpIfFalseKeep: {"jumpiffalsekeep", 1}, opJumpIfTrueKeep: {"jumpiftruekeep", 1},
	opJumpIfNotNullishKeep: {"jumpifnotnullishkeep", 1}, opJumpIfNullish: {"jumpifnullish", 1},
	opJumpIfNotUndef: {"jumpifnotundef", 1}, opJumpIfEqInt: {"jumpifeqint", 3},
	opThrow: {"throw", 0}, opTryEnter: {"tryenter", 1}, opTryExit: {"tryexit", 0}, opThrowRef: {"throwref", 1},
	opThrowConst: {"throwconst", 1}, opThrowTypeError: {"throwtypeerror", 1}, opCheckCoercible: {"checkcoercible", 0},
	opGetIterator: {"getiterator", 0}, opGetAsyncIterator: {"getasynciterator", 0}, opGetIteratorV: {"getiteratorv", 0}, opIterStep: {"iterstep", 2},
	opIterClose: {"iterclose", 1}, opIterCloseQuiet: {"itercloseq", 1}, opIterCallNext: {"itercallnext", 1},
	opIterResult: {"iterresult", 1}, opAsyncIterClose: {"asyncitercl", 2}, opAsyncIterCloseQuiet: {"asynciterclq", 2},
	opAsyncIterCheck: {"asyncitercheck", 0}, opResumeAwaitQuiet: {"resumeawaitq", 0}, opDestructStep: {"destructstep", 1}, opDestructRest: {"destructrest", 1},
	opDestructClose: {"destructclose", 1}, opForInStart: {"forinstart", 0}, opForInNext: {"forinnext", 2},
	opInitialYield: {"initialyield", 0}, opYield: {"yield", 0}, opYieldRaw: {"yieldraw", 0}, opAwait: {"await", 0},
	opResumeGen: {"resumegen", 1}, opResumeAwait: {"resumeawait", 0}, opDelegateCall: {"delegatecall", 2},
	opDelegateCheck: {"delegatecheck", 2}, opAsyncGenResult: {"asyncgenresult", 0},
	opDebugger: {"debugger", 0}, opCheckThisInit: {"checkthisinit", 0}, opThrowSuperTwice: {"throwsupertwice", 0},
	opLoopHint: {"loophint", 0}, opInitFields: {"initfields", 0}, opJumpIfNullishCall: {"jumpifnullishcall", 1},
	opGetImport: {"getimport", 2}, opImportCall: {"importcall", 0}, opImportMeta: {"importmeta", 0},
	opResolveName: {"resolvename", 1}, opGetRef: {"getref", 1}, opPutRef: {"putref", 2},
	opToPropertyKeyObj: {"topropertykeyobj", 0}, opCaseJump: {"casejump", 2},
	opArrayLit:     {"arraylit", 1},
	opSwitchScan:   {"switchscan", 2},
	opSwitchResume: {"switchresume", 3},
	opFThisGetProp: {"f:this+getprop", 0}, opFArgGetProp: {"f:getarg+getprop", 1}, opFLocalGetProp: {"f:getlocal+getprop", 1},
	opFLocalLocal: {"f:getlocal+getlocal", 1}, opFLocalInt: {"f:getlocal+int", 1}, opFArgLocal: {"f:getarg+getlocal", 1},
	opFLocalArg: {"f:getlocal+getarg", 1}, opFArgArg: {"f:getarg+getarg", 1}, opFArgInt: {"f:getarg+int", 1},
	opFPutLocalGetLocal: {"f:putlocal+getlocal", 1}, opFPutPropPop: {"f:putprop+pop", 2},
	opFLtJumpF: {"f:lt+jumpiffalse", 0}, opFGtJumpF: {"f:gt+jumpiffalse", 0}, opFLeJumpF: {"f:le+jumpiffalse", 0},
	opFGeJumpF: {"f:ge+jumpiffalse", 0}, opFSeqJumpF: {"f:seq+jumpiffalse", 0}, opFSneJumpF: {"f:sne+jumpiffalse", 0},
	opFSeqJumpT: {"f:seq+jumpiftrue", 0}, opFSneJumpT: {"f:sne+jumpiftrue", 0},
	opFEnvJumpTK: {"f:getenv+jumpiftruekeep", 2}, opFEnvBitXor: {"f:getenv+bitxor", 2}, opFEnvChkBitXor: {"f:getenvchk+bitxor", 3},
	opFLocalGetElem:      {"f:getlocal+getlocal+getelem", 1},
	opFLocalLtLocalJumpF: {"f:getlocal+getlocal+lt+jf", 1},
	opFLocalLeLocalJumpF: {"f:getlocal+getlocal+le+jf", 1},
	opFLocalIntLtJumpF:   {"f:getlocal+int+lt+jf", 1},
	opFIncLocal:          {"f:inc+local", 1},
	opFDecLocal:          {"f:dec+local", 1},
}

// fusedOps maps an instruction pair to its superinstruction.
var fusedOps = map[[2]int32]int32{
	{opThis, opGetProp}: opFThisGetProp, {opGetArg, opGetProp}: opFArgGetProp, {opGetLocal, opGetProp}: opFLocalGetProp,
	{opGetLocal, opGetLocal}: opFLocalLocal, {opGetLocal, opInt}: opFLocalInt, {opGetArg, opGetLocal}: opFArgLocal,
	{opGetLocal, opGetArg}: opFLocalArg, {opGetArg, opGetArg}: opFArgArg, {opGetArg, opInt}: opFArgInt,
	{opPutLocal, opGetLocal}: opFPutLocalGetLocal, {opPutProp, opPop}: opFPutPropPop,
	{opLt, opJumpIfFalse}: opFLtJumpF, {opGt, opJumpIfFalse}: opFGtJumpF, {opLe, opJumpIfFalse}: opFLeJumpF,
	{opGe, opJumpIfFalse}: opFGeJumpF, {opSeq, opJumpIfFalse}: opFSeqJumpF, {opSne, opJumpIfFalse}: opFSneJumpF,
	{opSeq, opJumpIfTrue}: opFSeqJumpT, {opSne, opJumpIfTrue}: opFSneJumpT,
	{opGetEnv, opJumpIfTrueKeep}: opFEnvJumpTK, {opGetEnv, opBitXor}: opFEnvBitXor, {opGetEnvChk, opBitXor}: opFEnvChkBitXor,
}

// fuseNext[first] lists the superinstructions starting with first.
var fuseNext = func() (t [numOps][]fusePair) {
	for k, f := range fusedOps {
		t[k[0]] = append(t[k[0]], fusePair{k[1], f})
	}
	return
}()

type fusePair struct{ second, fused int32 }

// multiFuse checks whether code[p:] starts a 3- or 4-instruction
// superinstruction sequence (leaving operands and subsequent instructions
// intact so mid-sequence jumps and fallbacks remain valid).
func multiFuse(code []int32, p int) (int32, bool) {
	if p >= len(code) || code[p] != opGetLocal {
		return 0, false
	}
	q := p + 2
	if q >= len(code) {
		return 0, false
	}
	switch code[q] {
	case opGetLocal:
		if q+2 < len(code) {
			switch code[q+2] {
			case opGetElem:
				return opFLocalGetElem, true
			case opLt:
				if q+4 < len(code) && code[q+3] == opJumpIfFalse {
					return opFLocalLtLocalJumpF, true
				}
			case opLe:
				if q+4 < len(code) && code[q+3] == opJumpIfFalse {
					return opFLocalLeLocalJumpF, true
				}
			}
		}
	case opInt:
		if q+4 < len(code) && code[q+2] == opLt && code[q+3] == opJumpIfFalse {
			return opFLocalIntLtJumpF, true
		}
	case opInc:
		if q+2 < len(code) && code[q+1] == opPutLocal && code[q+2] == code[p+1] {
			return opFIncLocal, true
		}
	case opDec:
		if q+2 < len(code) && code[q+1] == opPutLocal && code[q+2] == code[p+1] {
			return opFDecLocal, true
		}
	}
	return 0, false
}

// fuse rewrites common instruction sequences into superinstructions (see
// opFThisGetProp). Code length and every pc stay the same.
func fuse(code []int32) {
	for p := 0; p < len(code); {
		op1 := code[p]
		if op1 < 0 || op1 >= numOps {
			return
		}
		q := p + 1 + opInfo[op1].n
		if f, ok := multiFuse(code, p); ok {
			code[p] = f
		} else if q < len(code) {
			if op2 := code[q]; op2 >= 0 && op2 < numOps && q+opInfo[op2].n < len(code) {
				if _, nextMulti := multiFuse(code, q); !nextMulti {
					for _, fp := range fuseNext[op1] {
						if fp.second == op2 {
							code[p] = fp.fused
							break
						}
					}
				}
			}
		}
		p = q
	}
}

// resume modes
const (
	resumeNext   = 0
	resumeThrow  = 1
	resumeReturn = 2
)

// define-method kinds
const (
	dmMethod = 0
	dmGetter = 1
	dmSetter = 2
)

// scopeDesc describes a runtime environment layout.
type scopeDesc struct {
	names       []string // slot names
	tdz         []bool   // slot starts uninitialized
	consts      []bool   // slot is immutable (const / class inner name)
	strictC     []bool   // assignment to immutable throws even in sloppy mode
	lex         []bool   // lexical binding (incl. block functions): eval may not var-declare over it
	isFuncScope bool     // function var scope (eval var target)
	size        int
}

// propIC is an inline cache entry for property access.
type propIC struct {
	shape   *Shape
	version uint32
	slot    int32
	shape2  *Shape // 2nd inline own-data slot (writable on put sites)
	ver2    uint32
	slot2   int32
	holder  *Object // non-nil: property found on this prototype
	hshape  *Shape
	hver    uint32
	trans   *transIC // add-property transition cache (put sites)
	deep    *protoIC // property found deeper in the prototype chain (get sites)
	poly    *polyIC  // further receiver shapes (see getPropSlow / putPropSlow)
}

// polyIC caches property reads for receiver shapes other than the one in
// the monomorphic propIC fields (filled round-robin).
type polyIC struct {
	e    [4]polyEntry
	next uint8
}

// polyEntry caches reading a property from ordinary objects of one shape:
// an own property (chain.n == 0), one found on the prototype chain
// (validated by the identity and shape of every object on the path; the
// holder is chain.protos[chain.n-1]), or an absent one (slot < 0: the path
// ends with a null prototype). Accessors are called with the receiver.
//
// Put sites use the same entries for further receiver shapes (see
// putPropSlow): nshape == nil caches a store into the own writable data
// slot slot, nshape != nil an add-property transition to nshape, valid
// while the prototype chain is exactly chain (ending with null).
type polyEntry struct {
	shape   *Shape
	version uint32
	slot    int32
	chain   protoIC
	nshape  *Shape
}

// protoIC caches a property found on a prototype at depth 1..maxTransProtos
// (data or accessor), validated by the identity and shape of every object
// on the path.
type protoIC struct {
	n      int
	protos [maxTransProtos]*Object
	shapes [maxTransProtos]*Shape
	vers   [maxTransProtos]uint32
	slot   int32
}

// deepSentinel marks a propIC holding a protoIC.
var deepSentinel = &Object{}

// transIC caches "add a new own data property" for objects of a given
// shape whose prototype chain is unchanged and lacks the key.
type transIC struct {
	newShape *Shape
	nprotos  int
	protos   [maxTransProtos]*Object
	pshapes  [maxTransProtos]*Shape
	pvers    [maxTransProtos]uint32
}

const maxTransProtos = 4

// transSentinel marks a propIC that holds a transition (so the own-slot
// fast path in the interpreter loop does not match it).
var transSentinel = &Object{}

// globalIC caches global lookups.
type globalIC struct {
	shape   *Shape
	version uint32
	slot    int32
	lex     *globalBinding
}

type pcPos struct {
	pc  int32
	pos int32
}

// FuncCode is one runtime's instance of the code of a function or script:
// what its closures and frames refer to. It is a header over three parts,
// so that a function that is never called costs little and code is not
// copied for every runtime that runs it:
//
//   - funcShape: the static shape (name, kind, length: what creating a
//     closure needs). Immutable.
//   - funcBody: the compiled code (bytecode, names, scope layouts, line
//     tables). Immutable once compiled, and shared by every runtime that
//     runs the script (code cache, PrecompiledScript). It is noBody until
//     a lazily compiled function is first called (lazy.go).
//   - funcState: this runtime's nested functions and its regexp and
//     template sites. noState until the function is compiled.
//
// The fields of the three parts are promoted, so code reads them as
// fields of the FuncCode. What the interpreter reads on every call, on
// every constant load and on every property access is in the header
// itself: this runtime's inline caches and constants, and copies of the
// body's code, nlocals and maxStack and of the shape's nparams and flags.
// Reading those through the body, shape or state pointer made calls and
// constant loads 4-9% slower (BenchmarkFib27, BenchmarkCalls,
// BenchmarkSwitchScanConst, BenchmarkObjectCreate). The copies shadow the
// promoted fields of the same names: the compiler writes them, and seal
// stores them in the body and shape; bind loads them (TestHeaderCopies).
// The header is 224 bytes (TestLazyStubSize); putting more of the body in
// it (names, nested functions, inline cache counts: 256 bytes) measured
// no faster.
type FuncCode struct {
	*funcShape
	*funcBody
	*funcState
	consts   []Value
	code     []int32
	nlocals  int
	maxStack int
	nparams  int
	shapeFlags
	ics    []propIC
	gics   []globalIC
	unit   *codeUnit // shared by every function of one compilation
	source *syntax.Source
	module *moduleRecord // owning module (all functions of a module)
	// lazy is set while the body is not compiled yet (see lazy.go): the
	// body and state are empty until Runtime.ensureCompiled runs, which
	// every frame setup does first.
	lazy      *lazyFunc
	srcString *jsString // cached Function.prototype.toString result
	nameVal   Value     // name as a string value (cached by makeClosure)
}

// funcShape is what is known of a function before its body is compiled
// (see setFuncShape). A stub's shape lives in its lazyFunc, the shape of
// compiled code in its funcBody.
type funcShape struct {
	name     string
	srcStart int
	srcEnd   int
	length   int // function .length
	nparams  int // formal parameter slots (args area size)
	kind     syntax.FuncKind
	shapeFlags
}

// shapeFlags are the flags of a funcShape (a FuncCode header has a copy).
type shapeFlags struct {
	strict       bool
	isArrow      bool
	isGen        bool
	isAsync      bool
	isClassCtor  bool
	isDerived    bool
	isMethod     bool // has home object (methods/getters/setters/ctors)
	simpleParams bool
}

// funcBody is the compiled code of a function or script. Nothing writes
// it after compilation: runtimes on different goroutines read the same
// body.
type funcBody struct {
	nlocals  int
	maxStack int
	nics     int32
	ngics    int32
	// static is not the first field: a FuncCode points to it and to the
	// body, and the memory walker (memacct.go) tells objects apart by
	// address.
	static        funcShape
	code          []int32
	names         []PropertyKey
	descs         []*scopeDesc
	switches      []*switchTable // opSwitchScan tables
	lines         []pcPos
	callNames     []callName // by increasing pc
	paramsEnd     int32      // pc where parameter initialization ends
	isTopLevel    bool
	isEval        bool
	needsArgs     bool
	isDefaultCtor bool
	// what few functions have (noRare for the others; set with rare)
	*bodyRare
	// share is set when the body is shared between runtimes (shareCode):
	// what newState needs to make a runtime's state for it. (An atomic
	// pointer also keeps it out of the memory walk of the runtimes: it
	// belongs to the code cache, like the bodies published for lazy
	// functions.)
	share atomic.Pointer[bodyShare]
}

// bodyRare holds the parts of a funcBody that few functions have.
type bodyRare struct {
	globals    []*globalDecls
	argMap     []int32  // mapped arguments: param index -> env slot (-1 unmapped)
	paramNames []string // bindings of the parameter scope (non-simple parameters only)
	// modules
	moduleDesc  *scopeDesc   // module body: environment layout
	moduleFuncs []moduleFunc // module body: hoisted function declarations
}

// funcState is one runtime's mutable state of compiled code (with the
// constants, which are in the header).
type funcState struct {
	funcs []*FuncCode
	// what few functions have (noSites for the others; set with sites)
	*stateSites
}

// stateSites holds the literal sites of a funcState.
type stateSites struct {
	templates []*templateSite
	regexps   []*regexpSite
}

// noBody and noState are the body and state of every function that is
// not compiled yet; noRare and noSites are the rare parts of every body
// and state without any. They stay empty: nothing may write through
// them (TestSharedEmptyCode).
var (
	noRare  = &bodyRare{}
	noSites = &stateSites{}
	noBody  = &funcBody{bodyRare: noRare}
	noState = &funcState{stateSites: noSites}
)

// newFuncCode returns the FuncCode of code about to be compiled, with a
// fresh body and state.
func newFuncCode(src *syntax.Source, unit *codeUnit) *FuncCode {
	b := &funcBody{bodyRare: noRare}
	return &FuncCode{funcShape: &b.static, funcBody: b, funcState: &funcState{stateSites: noSites}, source: src, unit: unit}
}

// bind makes fc the header of the body b with the shape sh, the state st
// and the constants consts, and loads its copies of their fields.
func (fc *FuncCode) bind(sh *funcShape, b *funcBody, st *funcState, consts []Value) {
	fc.funcShape, fc.funcBody, fc.funcState, fc.consts = sh, b, st, consts
	fc.code, fc.nlocals, fc.maxStack = b.code, b.nlocals, b.maxStack
	fc.nparams, fc.shapeFlags = sh.nparams, sh.shapeFlags
}

// seal stores what the compiler wrote in the header of the code it
// compiled (see FuncCode) in its body and shape.
func (fc *FuncCode) seal() {
	b, sh := fc.funcBody, fc.funcShape
	b.code, b.nlocals, b.maxStack = fc.code, fc.nlocals, fc.maxStack
	sh.nparams, sh.shapeFlags = fc.nparams, fc.shapeFlags
}

// headerStale reports which copy in fc's header differs from the body or
// shape ("" if none): tests and lazyVerify.
func (fc *FuncCode) headerStale() string {
	b, sh := fc.funcBody, fc.funcShape
	switch {
	case len(fc.code) != len(b.code) || len(fc.code) > 0 && &fc.code[0] != &b.code[0]:
		return "code"
	case fc.nlocals != b.nlocals:
		return "nlocals"
	case fc.maxStack != b.maxStack:
		return "maxStack"
	case fc.nparams != sh.nparams:
		return "nparams"
	case fc.shapeFlags != sh.shapeFlags:
		return "flags"
	}
	return ""
}

// rare returns the bodyRare of code being compiled, for writing.
func (fc *FuncCode) rare() *bodyRare {
	if fc.bodyRare == noRare {
		fc.funcBody.bodyRare = &bodyRare{}
	}
	return fc.bodyRare
}

// sites returns the stateSites of code being compiled, for writing.
func (fc *FuncCode) sites() *stateSites {
	if fc.stateSites == noSites {
		fc.funcState.stateSites = &stateSites{}
	}
	return fc.stateSites
}

// codeUnit is what all functions compiled from one source share.
type codeUnit struct {
	tag any // host tag (RunScriptTagged / Script.SetTag)
	// referrer is the URL of the script or module whose code created this
	// eval / Function code ([[ScriptOrModule]] of the active script or
	// module at creation), used as the referrer of import() inside it
	referrer string
	// eval is set for eval and Function code: where it was created (the
	// "eval at" part of its stack frames)
	eval *evalOrigin
	// sourceURL caches the script's "//# sourceURL=" name (stacktrace.go)
	sourceURL     string
	sourceURLDone bool
}

// callName names the callee of a call instruction (for error messages).
type callName struct {
	pc   int32
	aux  int32 // site kind and property name: see siteAux (callprinter.go)
	name string
}

// callNameAt returns the callee name recorded for the call at pc.
func (fc *FuncCode) callNameAt(pc int) (string, bool) {
	cn := fc.callNames
	i := sort.Search(len(cn), func(i int) bool { return int(cn[i].pc) >= pc })
	if i < len(cn) && int(cn[i].pc) == pc {
		return cn[i].name, true
	}
	return "", false
}

type moduleFunc struct {
	fn   int32 // index into funcs
	slot int32 // module environment slot
}

type templateSite struct {
	cooked []Value
	raw    []Value
	obj    *Object
}

type regexpSite struct {
	pattern  string
	flags    string
	compiled any
	armed    bool // step limit / interrupt hook installed
}

type globalDecls struct {
	vars   []string
	funcs  []string
	lets   []string
	consts []string
}

// position maps a pc to source line/col.
func (fc *FuncCode) position(pc int) (int, int) {
	if fc.source == nil || len(fc.lines) == 0 {
		return 0, 0
	}
	i := sort.Search(len(fc.lines), func(i int) bool { return int(fc.lines[i].pc) > pc }) - 1
	if i < 0 {
		i = 0
	}
	return fc.source.Position(int(fc.lines[i].pos))
}

// paramStart is the source offset of the '(' opening the function's
// parameter list, or its start when there is none before the body (an
// arrow function with one bare parameter). The scan is bounded.
func (fc *FuncCode) paramStart() int {
	if fc.source == nil {
		return 0
	}
	t := fc.source.Text
	end := min(fc.srcEnd, len(t), fc.srcStart+4096)
	for i := fc.srcStart; i >= 0 && i < end; i++ {
		switch t[i] {
		case '(':
			return i
		case '{', '=':
			return fc.srcStart
		}
	}
	return fc.srcStart
}

// sourceOffsetAt is the offset in the source text of the position key
// (as positionAt), for CallSite.getPosition.
func (fc *FuncCode) sourceOffsetAt(key int) int {
	if fc.source == nil {
		return 0
	}
	if key == posFuncStart {
		return fc.srcStart
	}
	if key == posParamStart {
		return fc.paramStart()
	}
	if len(fc.lines) == 0 {
		return 0
	}
	i := sort.Search(len(fc.lines), func(i int) bool { return int(fc.lines[i].pc) > key }) - 1
	if i < 0 {
		i = 0
	}
	return int(fc.lines[i].pos)
}

// positionKey returns the key (for positionAt) of the instruction at pc,
// which the frame is executing.
func (fc *FuncCode) positionKey(pc int) int {
	if pc >= 0 && pc < len(fc.code) {
		switch op := fc.code[pc]; op {
		case opFThisGetProp, opFArgGetProp, opFLocalGetProp:
			// a fused load + property access: the access has the position
			return pc + 1 + opInfo[op].n
		}
	}
	return pc
}

// positionAt maps a position key to source line/col.
func (fc *FuncCode) positionAt(key int) (int, int) {
	if key == posFuncStart || key == posParamStart {
		if fc.source == nil {
			return 0, 0
		}
		if key == posParamStart {
			return fc.source.Position(fc.paramStart())
		}
		return fc.source.Position(fc.srcStart)
	}
	return fc.position(key)
}

// inferredName is the name V8 infers for an anonymous function from the
// assignment or property it is the value of ("o.f"); "" if none.
func (fc *FuncCode) inferredName() string { return "" }

// disassemble renders bytecode for debugging.
func (fc *FuncCode) disassemble() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "function %s (params=%d locals=%d stack=%d)\n", fc.name, fc.nparams, fc.nlocals, fc.maxStack)
	for pc := 0; pc < len(fc.code); {
		op := fc.code[pc]
		if op < 0 || op >= numOps {
			fmt.Fprintf(&sb, "%5d ??? %d\n", pc, op)
			pc++
			continue
		}
		d := opInfo[op]
		fmt.Fprintf(&sb, "%5d %s", pc, d.name)
		for i := 1; i <= d.n; i++ {
			fmt.Fprintf(&sb, " %d", fc.code[pc+i])
		}
		switch op {
		case opGetProp, opPutProp, opGetMethod, opGetGlobal, opPutGlobal, opGetName, opPutName, opDeleteProp, opDefineFieldName:
			fmt.Fprintf(&sb, "  ; %s", fc.names[fc.code[pc+1]].String())
		case opConst:
			fmt.Fprintf(&sb, "  ; %v", fc.consts[fc.code[pc+1]].Export())
		}
		sb.WriteByte('\n')
		pc += 1 + d.n
	}
	for _, f := range fc.funcs {
		sb.WriteString(f.disassemble())
	}
	return sb.String()
}

var emptyPropICs = []propIC{}

// allocICs allocates the code's inline caches (on first execution, so
// functions that never run do not pay for them). Leaving ics non-nil
// (emptyPropICs when nics == 0) also marks the FuncCode as compiled and
// ready for the inline call fast path.
func (fc *FuncCode) allocICs() {
	if fc.nics > 0 {
		fc.ics = make([]propIC, int(fc.nics))
	} else {
		fc.ics = emptyPropICs
	}
	if fc.ngics > 0 {
		fc.gics = make([]globalIC, int(fc.ngics))
	}
}
