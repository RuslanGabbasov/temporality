//! Детерминированный мини-интерпретатор выражений (`ExprEngine`).
//!
//! Грамматика: литералы, идентификаторы с доступом к полям (`a.b`, `a[i]`),
//! арифметика, сравнения, логические операции, тернарный оператор, условия и
//! агрегации (функции). Никаких циклов, побочных эффектов — только через SDK с
//! проверкой capabilities. Тот же контракт (`ExtensionEngine`), что и у Rune.

use std::collections::BTreeMap;

use serde_json::{Map as JsonMap, Value as Json};

use crate::engine::{ExecOutcome, ExtensionEngine, ScriptRequest};
use crate::error::ExtensionError;
use crate::sandbox::ExecEnv;

// --- Лексер -----------------------------------------------------------------

#[derive(Debug, Clone, PartialEq)]
enum Token {
    Number(f64),
    Str(String),
    Ident(String),
    True,
    False,
    Null,
    LParen,
    RParen,
    LBracket,
    RBracket,
    LBrace,
    RBrace,
    Comma,
    Dot,
    Question,
    Colon,
    Plus,
    Minus,
    Star,
    Slash,
    Percent,
    Bang,
    EqEq,
    NotEq,
    Lt,
    LtEq,
    Gt,
    GtEq,
    AndAnd,
    OrOr,
}

fn tokenize(source: &str) -> Result<Vec<Token>, ExtensionError> {
    let chars: Vec<char> = source.chars().collect();
    let mut tokens = Vec::new();
    let mut i = 0;
    let err = |msg: &str| ExtensionError::Script(format!("lex error: {msg}"));
    while i < chars.len() {
        let c = chars[i];
        match c {
            ' ' | '\t' | '\n' | '\r' => i += 1,
            '(' => {
                tokens.push(Token::LParen);
                i += 1;
            }
            ')' => {
                tokens.push(Token::RParen);
                i += 1;
            }
            '[' => {
                tokens.push(Token::LBracket);
                i += 1;
            }
            ']' => {
                tokens.push(Token::RBracket);
                i += 1;
            }
            '{' => {
                tokens.push(Token::LBrace);
                i += 1;
            }
            '}' => {
                tokens.push(Token::RBrace);
                i += 1;
            }
            ',' => {
                tokens.push(Token::Comma);
                i += 1;
            }
            '.' => {
                tokens.push(Token::Dot);
                i += 1;
            }
            '?' => {
                tokens.push(Token::Question);
                i += 1;
            }
            ':' => {
                tokens.push(Token::Colon);
                i += 1;
            }
            '+' => {
                tokens.push(Token::Plus);
                i += 1;
            }
            '-' => {
                tokens.push(Token::Minus);
                i += 1;
            }
            '*' => {
                tokens.push(Token::Star);
                i += 1;
            }
            '/' => {
                tokens.push(Token::Slash);
                i += 1;
            }
            '%' => {
                tokens.push(Token::Percent);
                i += 1;
            }
            '!' => {
                if chars.get(i + 1) == Some(&'=') {
                    tokens.push(Token::NotEq);
                    i += 2;
                } else {
                    tokens.push(Token::Bang);
                    i += 1;
                }
            }
            '=' => {
                if chars.get(i + 1) == Some(&'=') {
                    tokens.push(Token::EqEq);
                    i += 2;
                } else {
                    return Err(err("'=' is not an assignment; use '=='"));
                }
            }
            '<' => {
                if chars.get(i + 1) == Some(&'=') {
                    tokens.push(Token::LtEq);
                    i += 2;
                } else {
                    tokens.push(Token::Lt);
                    i += 1;
                }
            }
            '>' => {
                if chars.get(i + 1) == Some(&'=') {
                    tokens.push(Token::GtEq);
                    i += 2;
                } else {
                    tokens.push(Token::Gt);
                    i += 1;
                }
            }
            '&' => {
                if chars.get(i + 1) == Some(&'&') {
                    tokens.push(Token::AndAnd);
                    i += 2;
                } else {
                    return Err(err("expected '&&'"));
                }
            }
            '|' => {
                if chars.get(i + 1) == Some(&'|') {
                    tokens.push(Token::OrOr);
                    i += 2;
                } else {
                    return Err(err("expected '||'"));
                }
            }
            '\'' | '"' => {
                let quote = c;
                i += 1;
                let mut text = String::new();
                while i < chars.len() && chars[i] != quote {
                    if chars[i] == '\\' {
                        i += 1;
                        match chars.get(i) {
                            Some('n') => text.push('\n'),
                            Some('t') => text.push('\t'),
                            Some(other) => text.push(*other),
                            None => return Err(err("unterminated escape")),
                        }
                    } else {
                        text.push(chars[i]);
                    }
                    i += 1;
                }
                if i >= chars.len() {
                    return Err(err("unterminated string"));
                }
                i += 1;
                tokens.push(Token::Str(text));
            }
            _ if c.is_ascii_digit() => {
                let start = i;
                while i < chars.len() && (chars[i].is_ascii_digit() || chars[i] == '.') {
                    i += 1;
                }
                let text: String = chars[start..i].iter().collect();
                let number: f64 = text
                    .parse()
                    .map_err(|_| err(&format!("invalid number: {text}")))?;
                tokens.push(Token::Number(number));
            }
            _ if c.is_ascii_alphabetic() || c == '_' => {
                let start = i;
                while i < chars.len() && (chars[i].is_ascii_alphanumeric() || chars[i] == '_') {
                    i += 1;
                }
                let text: String = chars[start..i].iter().collect();
                match text.as_str() {
                    "true" => tokens.push(Token::True),
                    "false" => tokens.push(Token::False),
                    "null" => tokens.push(Token::Null),
                    _ => tokens.push(Token::Ident(text)),
                }
            }
            _ => return Err(err(&format!("unexpected character: {c}"))),
        }
    }
    Ok(tokens)
}

// --- Синтаксическое дерево ---------------------------------------------------

#[derive(Debug, Clone, PartialEq)]
enum Expr {
    Literal(Json),
    Var(String),
    Field(Box<Expr>, String),
    Index(Box<Expr>, Box<Expr>),
    UnaryNeg(Box<Expr>),
    UnaryNot(Box<Expr>),
    Binary(Token, Box<Expr>, Box<Expr>),
    Ternary(Box<Expr>, Box<Expr>, Box<Expr>),
    Call(String, Vec<Expr>),
}

struct Parser {
    tokens: Vec<Token>,
    pos: usize,
}

impl Parser {
    fn script_error(msg: impl Into<String>) -> ExtensionError {
        ExtensionError::Script(msg.into())
    }

    fn peek(&self) -> Option<&Token> {
        self.tokens.get(self.pos)
    }

    fn next(&mut self) -> Result<Token, ExtensionError> {
        let token = self
            .tokens
            .get(self.pos)
            .cloned()
            .ok_or_else(|| Self::script_error("unexpected end of expression"))?;
        self.pos += 1;
        Ok(token)
    }

    fn expect(&mut self, token: Token) -> Result<(), ExtensionError> {
        let actual = self.next()?;
        if actual == token {
            Ok(())
        } else {
            Err(Self::script_error(format!("expected {token:?}, got {actual:?}")))
        }
    }

    fn parse_expr(&mut self) -> Result<Expr, ExtensionError> {
        let condition = self.parse_or()?;
        if self.peek() == Some(&Token::Question) {
            self.next()?;
            let then = self.parse_expr()?;
            self.expect(Token::Colon)?;
            let otherwise = self.parse_expr()?;
            return Ok(Expr::Ternary(Box::new(condition), Box::new(then), Box::new(otherwise)));
        }
        Ok(condition)
    }

    fn parse_or(&mut self) -> Result<Expr, ExtensionError> {
        let mut left = self.parse_and()?;
        while self.peek() == Some(&Token::OrOr) {
            self.next()?;
            let right = self.parse_and()?;
            left = Expr::Binary(Token::OrOr, Box::new(left), Box::new(right));
        }
        Ok(left)
    }

    fn parse_and(&mut self) -> Result<Expr, ExtensionError> {
        let mut left = self.parse_cmp()?;
        while self.peek() == Some(&Token::AndAnd) {
            self.next()?;
            let right = self.parse_cmp()?;
            left = Expr::Binary(Token::AndAnd, Box::new(left), Box::new(right));
        }
        Ok(left)
    }

    fn parse_cmp(&mut self) -> Result<Expr, ExtensionError> {
        let mut left = self.parse_add()?;
        loop {
            let op = match self.peek() {
                Some(Token::EqEq) => Token::EqEq,
                Some(Token::NotEq) => Token::NotEq,
                Some(Token::Lt) => Token::Lt,
                Some(Token::LtEq) => Token::LtEq,
                Some(Token::Gt) => Token::Gt,
                Some(Token::GtEq) => Token::GtEq,
                _ => break,
            };
            self.next()?;
            let right = self.parse_add()?;
            left = Expr::Binary(op, Box::new(left), Box::new(right));
        }
        Ok(left)
    }

    fn parse_add(&mut self) -> Result<Expr, ExtensionError> {
        let mut left = self.parse_mul()?;
        loop {
            let op = match self.peek() {
                Some(Token::Plus) => Token::Plus,
                Some(Token::Minus) => Token::Minus,
                _ => break,
            };
            self.next()?;
            let right = self.parse_mul()?;
            left = Expr::Binary(op, Box::new(left), Box::new(right));
        }
        Ok(left)
    }

    fn parse_mul(&mut self) -> Result<Expr, ExtensionError> {
        let mut left = self.parse_unary()?;
        loop {
            let op = match self.peek() {
                Some(Token::Star) => Token::Star,
                Some(Token::Slash) => Token::Slash,
                Some(Token::Percent) => Token::Percent,
                _ => break,
            };
            self.next()?;
            let right = self.parse_unary()?;
            left = Expr::Binary(op, Box::new(left), Box::new(right));
        }
        Ok(left)
    }

    fn parse_unary(&mut self) -> Result<Expr, ExtensionError> {
        match self.peek() {
            Some(Token::Minus) => {
                self.next()?;
                Ok(Expr::UnaryNeg(Box::new(self.parse_unary()?)))
            }
            Some(Token::Bang) => {
                self.next()?;
                Ok(Expr::UnaryNot(Box::new(self.parse_unary()?)))
            }
            _ => self.parse_primary(),
        }
    }

    /// Карта выражений `{"key": expr, ...}`: порядок ключей сохраняется,
    /// каждое выражение видит ранее вычисленные ключи.
    fn parse_map(&mut self) -> Result<Vec<(String, Expr)>, ExtensionError> {
        self.expect(Token::LBrace)?;
        let mut entries = Vec::new();
        if self.peek() == Some(&Token::RBrace) {
            self.next()?;
            return Ok(entries);
        }
        loop {
            let key = match self.next()? {
                Token::Str(key) => key,
                other => {
                    return Err(Self::script_error(format!(
                        "map key must be a string, got {other:?}"
                    )))
                }
            };
            self.expect(Token::Colon)?;
            let value = self.parse_expr()?;
            entries.push((key, value));
            match self.next()? {
                Token::Comma => {
                    if self.peek() == Some(&Token::RBrace) {
                        self.next()?;
                        break;
                    }
                }
                Token::RBrace => break,
                other => {
                    return Err(Self::script_error(format!(
                        "expected ',' or '}}' in map, got {other:?}"
                    )))
                }
            }
        }
        Ok(entries)
    }

    fn parse_primary(&mut self) -> Result<Expr, ExtensionError> {
        let mut expr = match self.next()? {
            Token::Number(n) => Expr::Literal(number_value(n)),
            Token::Str(s) => Expr::Literal(Json::String(s)),
            Token::True => Expr::Literal(Json::Bool(true)),
            Token::False => Expr::Literal(Json::Bool(false)),
            Token::Null => Expr::Literal(Json::Null),
            Token::LParen => {
                let inner = self.parse_expr()?;
                self.expect(Token::RParen)?;
                inner
            }
            Token::Ident(name) => {
                if self.peek() == Some(&Token::LParen) {
                    self.next()?;
                    let mut args = Vec::new();
                    if self.peek() != Some(&Token::RParen) {
                        loop {
                            args.push(self.parse_expr()?);
                            if self.peek() == Some(&Token::Comma) {
                                self.next()?;
                            } else {
                                break;
                            }
                        }
                    }
                    self.expect(Token::RParen)?;
                    Expr::Call(name, args)
                } else {
                    Expr::Var(name)
                }
            }
            other => {
                return Err(Self::script_error(format!("unexpected token: {other:?}")));
            }
        };
        loop {
            match self.peek() {
                Some(Token::Dot) => {
                    self.next()?;
                    match self.next()? {
                        Token::Ident(field) => expr = Expr::Field(Box::new(expr), field),
                        other => {
                            return Err(Self::script_error(format!(
                                "expected field name after '.', got {other:?}"
                            )))
                        }
                    }
                }
                Some(Token::LBracket) => {
                    self.next()?;
                    let index = self.parse_expr()?;
                    self.expect(Token::RBracket)?;
                    expr = Expr::Index(Box::new(expr), Box::new(index));
                }
                _ => break,
            }
        }
        Ok(expr)
    }
}

/// Разбор выражения в синтаксическое дерево (внутренний API движка).
fn parse_expression(source: &str) -> Result<Expr, ExtensionError> {
    let tokens = tokenize(source)?;
    if tokens.is_empty() {
        return Err(ExtensionError::Script("empty expression".into()));
    }
    let mut parser = Parser {
        tokens,
        pos: 0,
    };
    let expr = parser.parse_expr()?;
    if parser.pos != parser.tokens.len() {
        return Err(ExtensionError::Script("trailing tokens after expression".into()));
    }
    Ok(expr)
}

// --- Вычисление --------------------------------------------------------------

fn number_value(n: f64) -> Json {
    if n.is_finite() && n.fract() == 0.0 && n.abs() < 9_007_199_254_740_992.0 {
        Json::from(n as i64)
    } else {
        Json::from(n)
    }
}

fn as_number(value: &Json) -> Option<f64> {
    value.as_f64()
}

fn truthy(value: &Json) -> bool {
    !matches!(value, Json::Null | Json::Bool(false))
}

fn estimate_size(value: &Json) -> u64 {
    value.to_string().len() as u64
}

fn get_path(root: &Json, path: &str) -> Json {
    let mut current = root;
    for part in path.split('.') {
        match current.get(part) {
            Some(next) => current = next,
            None => return Json::Null,
        }
    }
    current.clone()
}

struct Evaluator<'a> {
    env: &'a ExecEnv,
    scope: BTreeMap<String, Json>,
}

impl Evaluator<'_> {
    fn error(msg: impl Into<String>) -> ExtensionError {
        ExtensionError::Script(msg.into())
    }

    fn eval(&mut self, expr: &Expr) -> Result<Json, ExtensionError> {
        self.env.tick()?;
        let value = self.eval_inner(expr)?;
        self.env.charge(estimate_size(&value))?;
        Ok(value)
    }

    fn eval_inner(&mut self, expr: &Expr) -> Result<Json, ExtensionError> {
        match expr {
            Expr::Literal(value) => Ok(value.clone()),
            Expr::Var(name) => self
                .scope
                .get(name)
                .cloned()
                .ok_or_else(|| Self::error(format!("unknown identifier: {name}"))),
            Expr::Field(target, field) => {
                let value = self.eval(target)?;
                Ok(value.get(field.as_str()).cloned().unwrap_or(Json::Null))
            }
            Expr::Index(target, index) => {
                let target = self.eval(target)?;
                let index = self.eval(index)?;
                if let Some(key) = index.as_str() {
                    return Ok(target.get(key).cloned().unwrap_or(Json::Null));
                }
                let i = index
                    .as_f64()
                    .and_then(|n| usize::try_from(n as i64).ok())
                    .ok_or_else(|| Self::error("index must be a string or integer"))?;
                match target.get(i) {
                    Some(value) => Ok(value.clone()),
                    None => Ok(Json::Null),
                }
            }
            Expr::UnaryNeg(inner) => {
                let value = self.eval(inner)?;
                let n = as_number(&value)
                    .ok_or_else(|| Self::error("unary '-' requires a number"))?;
                Ok(number_value(-n))
            }
            Expr::UnaryNot(inner) => {
                let value = self.eval(inner)?;
                Ok(Json::Bool(!truthy(&value)))
            }
            Expr::Ternary(condition, then, otherwise) => {
                if truthy(&self.eval(condition)?) {
                    self.eval(then)
                } else {
                    self.eval(otherwise)
                }
            }
            Expr::Binary(op, left, right) => self.eval_binary(op, left, right),
            Expr::Call(name, args) => self.eval_call(name, args),
        }
    }

    fn eval_binary(
        &mut self,
        op: &Token,
        left: &Expr,
        right: &Expr,
    ) -> Result<Json, ExtensionError> {
        if *op == Token::AndAnd {
            return Ok(Json::Bool(truthy(&self.eval(left)?) && truthy(&self.eval(right)?)));
        }
        if *op == Token::OrOr {
            return Ok(Json::Bool(truthy(&self.eval(left)?) || truthy(&self.eval(right)?)));
        }
        let left = self.eval(left)?;
        let right = self.eval(right)?;
        match op {
            Token::Plus => match (&left, &right) {
                (Json::String(a), Json::String(b)) => Ok(Json::String(format!("{a}{b}"))),
                _ => match (as_number(&left), as_number(&right)) {
                    (Some(a), Some(b)) => Ok(number_value(a + b)),
                    _ => Err(Self::error("'+' requires two numbers or two strings")),
                },
            },
            Token::Minus | Token::Star | Token::Slash | Token::Percent => {
                let a = as_number(&left)
                    .ok_or_else(|| Self::error("arithmetic requires numbers"))?;
                let b = as_number(&right)
                    .ok_or_else(|| Self::error("arithmetic requires numbers"))?;
                let result = match op {
                    Token::Minus => a - b,
                    Token::Star => a * b,
                    Token::Slash => {
                        if b == 0.0 {
                            return Err(Self::error("division by zero"));
                        }
                        a / b
                    }
                    Token::Percent => {
                        if b == 0.0 {
                            return Err(Self::error("division by zero"));
                        }
                        a % b
                    }
                    _ => unreachable!(),
                };
                Ok(number_value(result))
            }
            Token::EqEq => Ok(Json::Bool(left == right)),
            Token::NotEq => Ok(Json::Bool(left != right)),
            Token::Lt | Token::LtEq | Token::Gt | Token::GtEq => {
                let ordering = compare(&left, &right)
                    .ok_or_else(|| Self::error("comparison requires numbers or strings"))?;
                Ok(Json::Bool(match op {
                    Token::Lt => ordering == std::cmp::Ordering::Less,
                    Token::LtEq => ordering != std::cmp::Ordering::Greater,
                    Token::Gt => ordering == std::cmp::Ordering::Greater,
                    Token::GtEq => ordering != std::cmp::Ordering::Less,
                    _ => unreachable!(),
                }))
            }
            other => Err(Self::error(format!("unsupported operator: {other:?}"))),
        }
    }

    fn eval_call(&mut self, name: &str, args: &[Expr]) -> Result<Json, ExtensionError> {
        let mut values = Vec::with_capacity(args.len());
        for arg in args {
            values.push(self.eval(arg)?);
        }
        let err = |msg: String| ExtensionError::Script(msg);
        match name {
            "count" | "len" => {
                let value = values
                    .first()
                    .ok_or_else(|| err(format!("{name} requires 1 argument")))?;
                Ok(number_value(match value {
                    Json::Array(items) => items.len() as f64,
                    Json::String(text) => text.chars().count() as f64,
                    Json::Object(map) => map.len() as f64,
                    Json::Null => 0.0,
                    _ => 1.0,
                }))
            }
            "sum" | "avg" | "min" | "max" => {
                let numbers = collect_numbers(&values, name)?;
                if numbers.is_empty() {
                    return Ok(Json::Null);
                }
                Ok(number_value(match name {
                    "sum" => numbers.iter().sum(),
                    "avg" => numbers.iter().sum::<f64>() / numbers.len() as f64,
                    "min" => numbers.iter().cloned().fold(f64::INFINITY, f64::min),
                    "max" => numbers.iter().cloned().fold(f64::NEG_INFINITY, f64::max),
                    _ => unreachable!(),
                }))
            }
            "first" | "last" => {
                let value = values
                    .first()
                    .ok_or_else(|| err(format!("{name} requires 1 argument")))?;
                let items = value
                    .as_array()
                    .ok_or_else(|| err(format!("{name} requires an array")))?;
                let picked = if name == "first" {
                    items.first()
                } else {
                    items.last()
                };
                Ok(picked.cloned().unwrap_or(Json::Null))
            }
            "where" => {
                if values.len() != 4 {
                    return Err(err("where(x, field, op, value) requires 4 arguments".into()));
                }
                let items = values[0]
                    .as_array()
                    .ok_or_else(|| err("where requires an array".into()))?;
                let field = values[1]
                    .as_str()
                    .ok_or_else(|| err("where field must be a string".into()))?;
                let op = values[2]
                    .as_str()
                    .ok_or_else(|| err("where op must be a string".into()))?;
                let expected = &values[3];
                let mut kept = Vec::new();
                for item in items {
                    self.env.tick()?;
                    let actual = get_path(item, field);
                    if compare_where(&actual, op, expected)? {
                        kept.push(item.clone());
                    }
                }
                Ok(Json::Array(kept))
            }
            "if" => {
                if values.len() != 3 {
                    return Err(err("if(condition, then, else) requires 3 arguments".into()));
                }
                Ok(if truthy(&values[0]) {
                    values[1].clone()
                } else {
                    values[2].clone()
                })
            }
            "coalesce" => Ok(values
                .into_iter()
                .find(|value| *value != Json::Null)
                .unwrap_or(Json::Null)),
            "round" | "floor" | "ceil" | "abs" => {
                let n = values
                    .first()
                    .and_then(as_number)
                    .ok_or_else(|| err(format!("{name} requires a number")))?;
                Ok(number_value(match name {
                    "round" => n.round(),
                    "floor" => n.floor(),
                    "ceil" => n.ceil(),
                    "abs" => n.abs(),
                    _ => unreachable!(),
                }))
            }
            "lower" | "upper" => {
                let text = values
                    .first()
                    .and_then(|v| v.as_str())
                    .ok_or_else(|| err(format!("{name} requires a string")))?;
                Ok(Json::String(if name == "lower" {
                    text.to_lowercase()
                } else {
                    text.to_uppercase()
                }))
            }
            "contains" => {
                if values.len() != 2 {
                    return Err(err("contains(x, y) requires 2 arguments".into()));
                }
                Ok(Json::Bool(match (&values[0], &values[1]) {
                    (Json::String(haystack), Json::String(needle)) => haystack.contains(needle.as_str()),
                    (Json::Array(items), needle) => items.contains(needle),
                    _ => return Err(err("contains requires strings or an array".into())),
                }))
            }
            "starts_with" => {
                let text = values
                    .first()
                    .and_then(|v| v.as_str())
                    .ok_or_else(|| err("starts_with requires a string".into()))?;
                let prefix = values
                    .get(1)
                    .and_then(|v| v.as_str())
                    .ok_or_else(|| err("starts_with requires a string".into()))?;
                Ok(Json::Bool(text.starts_with(prefix)))
            }
            "join" => {
                let items = values
                    .first()
                    .and_then(|v| v.as_array())
                    .ok_or_else(|| err("join requires an array".into()))?;
                let sep = values.get(1).and_then(|v| v.as_str()).unwrap_or("");
                let parts: Vec<String> = items
                    .iter()
                    .map(|item| match item {
                        Json::String(text) => text.clone(),
                        other => other.to_string(),
                    })
                    .collect();
                Ok(Json::String(parts.join(sep)))
            }
            // --- Ограниженный SDK (capabilities) --------------------------------
            "event_get" => {
                let key = arg_str(&values, 0, "event_get")?;
                Ok(self.env.event_get(key)?.unwrap_or(Json::Null))
            }
            "event_put" => {
                let kind = arg_str(&values, 0, "event_put")?;
                let payload = values.get(1).cloned().unwrap_or(Json::Null);
                self.env.event_put(kind, payload)?;
                Ok(Json::Null)
            }
            "metric_get" => {
                let key = arg_str(&values, 0, "metric_get")?;
                Ok(match self.env.metric_get(key)? {
                    Some(value) => number_value(value),
                    None => Json::Null,
                })
            }
            "metric_set" => {
                let key = arg_str(&values, 0, "metric_set")?;
                let value = values
                    .get(1)
                    .and_then(as_number)
                    .ok_or_else(|| err("metric_set requires a number".into()))?;
                self.env.metric_set(key, value)?;
                Ok(Json::Null)
            }
            "state_get" => {
                let key = arg_str(&values, 0, "state_get")?;
                Ok(self.env.state_get(key)?.unwrap_or(Json::Null))
            }
            "state_set" => {
                let key = arg_str(&values, 0, "state_set")?;
                let value = values.get(1).cloned().unwrap_or(Json::Null);
                self.env.state_set(key, value)?;
                Ok(Json::Null)
            }
            // Сетевых и файловых API в языке нет — вызов невозможен по построению.
            other => Err(err(format!("unknown function: {other}"))),
        }
    }
}

fn arg_str<'a>(values: &'a [Json], index: usize, name: &str) -> Result<&'a str, ExtensionError> {
    values
        .get(index)
        .and_then(|v| v.as_str())
        .ok_or_else(|| ExtensionError::Script(format!("{name} requires a string argument")))
}

fn collect_numbers(values: &[Json], name: &str) -> Result<Vec<f64>, ExtensionError> {
    let (items, field) = match values {
        [Json::Array(items)] => (items, None),
        [Json::Array(items), Json::String(field)] => (items, Some(field.as_str())),
        _ => {
            return Err(ExtensionError::Script(format!(
                "{name} requires an array and an optional field"
            )))
        }
    };
    let mut numbers = Vec::new();
    for item in items {
        let value = match field {
            Some(path) => get_path(item, path),
            None => item.clone(),
        };
        if let Some(n) = as_number(&value) {
            numbers.push(n);
        }
    }
    Ok(numbers)
}

fn compare(left: &Json, right: &Json) -> Option<std::cmp::Ordering> {
    match (left, right) {
        (Json::String(a), Json::String(b)) => Some(a.cmp(b)),
        _ => {
            let a = as_number(left)?;
            let b = as_number(right)?;
            Some(a.partial_cmp(&b)?)
        }
    }
}

fn compare_where(actual: &Json, op: &str, expected: &Json) -> Result<bool, ExtensionError> {
    if op == "contains" {
        return Ok(match (actual, expected) {
            (Json::String(haystack), Json::String(needle)) => haystack.contains(needle.as_str()),
            (Json::Array(items), needle) => items.contains(needle),
            _ => false,
        });
    }
    let ordering = compare(actual, expected).ok_or_else(|| {
        ExtensionError::Script("where comparison requires numbers or strings".into())
    })?;
    Ok(match op {
        "==" => actual == expected || ordering == std::cmp::Ordering::Equal,
        "!=" => actual != expected && ordering != std::cmp::Ordering::Equal,
        "<" => ordering == std::cmp::Ordering::Less,
        "<=" => ordering != std::cmp::Ordering::Greater,
        ">" => ordering == std::cmp::Ordering::Greater,
        ">=" => ordering != std::cmp::Ordering::Less,
        other => {
            return Err(ExtensionError::Script(format!(
                "unknown where operator: {other}"
            )))
        }
    })
}

// --- Программа и движок -------------------------------------------------------

enum Program {
    Single(Expr),
    Map(Vec<(String, Expr)>),
}

fn parse_program(source: &str) -> Result<Program, ExtensionError> {
    let trimmed = source.trim();
    if trimmed.starts_with('{') {
        let tokens = tokenize(trimmed)?;
        let mut parser = Parser {
            tokens,
            pos: 0,
        };
        let entries = parser.parse_map()?;
        if parser.pos != parser.tokens.len() {
            return Err(ExtensionError::Script("trailing tokens after map".into()));
        }
        Ok(Program::Map(entries))
    } else {
        Ok(Program::Single(parse_expression(trimmed)?))
    }
}

/// Детерминированный движок выражений.
#[derive(Debug, Default, Clone, Copy)]
pub struct ExprEngine;

impl ExtensionEngine for ExprEngine {
    fn name(&self) -> &'static str {
        "expr"
    }

    fn run(&self, request: &ScriptRequest, env: &ExecEnv) -> Result<ExecOutcome, ExtensionError> {
        let program = parse_program(&request.source)?;
        env.mark_execution_start();
        let mut scope: BTreeMap<String, Json> = match &request.input {
            Json::Object(map) => map.iter().map(|(k, v)| (k.clone(), v.clone())).collect(),
            other => {
                let mut map = BTreeMap::new();
                map.insert("value".to_string(), other.clone());
                map
            }
        };
        let state = match program {
            Program::Single(expr) => {
                let mut evaluator = Evaluator { env, scope };
                evaluator.eval(&expr)?
            }
            Program::Map(entries) => {
                let mut out = JsonMap::new();
                for (key, expr) in entries {
                    let value = {
                        let mut evaluator = Evaluator {
                            env,
                            scope: scope.clone(),
                        };
                        evaluator.eval(&expr)?
                    };
                    scope.insert(key.clone(), value.clone());
                    out.insert(key, value);
                }
                Json::Object(out)
            }
        };
        let effects = env.clone().finish();
        Ok(ExecOutcome {
            state,
            events: effects.events,
            metrics: effects.metrics,
            usage: effects.usage,
        })
    }

    fn validate(&self, source: &str) -> Result<(), ExtensionError> {
        parse_program(source).map(|_| ())
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::capabilities::CapabilitySet;
    use crate::manifest::ResourceLimits;
    use crate::sandbox::CancelHandle;

    fn run_expr(source: &str, input: Json) -> Result<Json, ExtensionError> {
        run_expr_with(source, input, &[], &Default::default())
    }

    fn run_expr_with(
        source: &str,
        input: Json,
        granted: &[&str],
        storage: &BTreeMap<String, Json>,
    ) -> Result<Json, ExtensionError> {
        let env = ExecEnv::new(
            "ext-expr",
            CapabilitySet::from_granted(&granted.iter().map(|c| c.to_string()).collect::<Vec<_>>())
                .unwrap(),
            ResourceLimits::default(),
            BTreeMap::new(),
            storage.clone(),
            CancelHandle::new(),
        );
        let request = ScriptRequest::new(
            crate::engine::ScriptKind::ComputedMetric,
            crate::engine::EngineKind::Expr,
            source,
            input,
        );
        let outcome = ExprEngine.run(&request, &env)?;
        Ok(outcome.state)
    }

    fn tasks() -> Json {
        serde_json::json!([
            {"title": "A", "status": "completed", "estimate": 30},
            {"title": "B", "status": "planned", "estimate": 10},
            {"title": "C", "status": "planned", "estimate": 20}
        ])
    }

    #[test]
    fn evaluates_expressions_and_precedence() {
        let input = serde_json::json!({"x": 7, "name": "day"});
        assert_eq!(run_expr("x * 2 + 1", input.clone()).unwrap(), serde_json::json!(15));
        assert_eq!(run_expr("(x + 1) * 2", input.clone()).unwrap(), serde_json::json!(16));
        assert_eq!(
            run_expr("x > 5 && name == 'day'", input.clone()).unwrap(),
            serde_json::json!(true)
        );
        assert_eq!(run_expr("!false", input).unwrap(), serde_json::json!(true));
    }

    #[test]
    fn evaluates_conditions_with_ternary_and_if() {
        let input = serde_json::json!({"load": 8});
        assert_eq!(
            run_expr("load > 5 ? 'busy' : 'calm'", input.clone()).unwrap(),
            serde_json::json!("busy")
        );
        assert_eq!(
            run_expr("if(load > 5, 'busy', 'calm')", input).unwrap(),
            serde_json::json!("busy")
        );
    }

    #[test]
    fn evaluates_aggregations_and_filters() {
        let input = serde_json::json!({"tasks": tasks()});
        assert_eq!(run_expr("count(tasks)", input.clone()).unwrap(), serde_json::json!(3));
        assert_eq!(
            run_expr("count(where(tasks, 'status', '==', 'planned'))", input.clone()).unwrap(),
            serde_json::json!(2)
        );
        assert_eq!(
            run_expr("sum(where(tasks, 'status', '==', 'planned'), 'estimate')", input.clone())
                .unwrap(),
            serde_json::json!(30)
        );
        assert_eq!(
            run_expr("avg(tasks, 'estimate')", input.clone()).unwrap(),
            serde_json::json!(20)
        );
        assert_eq!(
            run_expr("max(tasks, 'estimate')", input.clone()).unwrap(),
            serde_json::json!(30)
        );
        assert_eq!(
            run_expr("first(where(tasks, 'estimate', '>=', 20)).title", input).unwrap(),
            serde_json::json!("A")
        );
    }

    #[test]
    fn expression_map_builds_computed_state() {
        let input = serde_json::json!({"tasks": tasks(), "events": []});
        let source = r#"{
            "planned": count(where(tasks, 'status', '==', 'planned')),
            "label": planned > 1 ? 'busy' : 'ok',
            "total_estimate": sum(tasks, 'estimate')
        }"#;
        let state = run_expr(source, input).unwrap();
        assert_eq!(
            state,
            serde_json::json!({"planned": 2, "label": "busy", "total_estimate": 60})
        );
    }

    #[test]
    fn rejects_unknown_identifiers_and_functions() {
        let input = serde_json::json!({});
        assert!(matches!(
            run_expr("missing + 1", input.clone()),
            Err(ExtensionError::Script(_))
        ));
        assert!(matches!(
            run_expr("os_exec('ls')", input.clone()),
            Err(ExtensionError::Script(_))
        ));
        assert!(matches!(
            run_expr("http_get('https://example.com')", input),
            Err(ExtensionError::Script(_))
        ));
    }

    #[test]
    fn sdk_calls_require_capabilities() {
        let input = serde_json::json!({});
        let denied = run_expr_with("state_get('k')", input.clone(), &[], &Default::default());
        assert!(matches!(
            denied,
            Err(ExtensionError::CapabilityDenied { .. })
        ));

        let mut storage = BTreeMap::new();
        storage.insert("k".to_string(), serde_json::json!(1));
        let allowed = run_expr_with(
            "state_get('k') + 1",
            input,
            &["widget:storage"],
            &storage,
        )
        .unwrap();
        assert_eq!(allowed, serde_json::json!(2));
    }

    #[test]
    fn sdk_can_write_state_and_metrics() {
        let env = ExecEnv::new(
            "ext-expr",
            CapabilitySet::from_granted(&["widget:storage".into(), "metrics:compute".into()])
                .unwrap(),
            ResourceLimits::default(),
            BTreeMap::new(),
            BTreeMap::new(),
            CancelHandle::new(),
        );
        let request = ScriptRequest::new(
            crate::engine::ScriptKind::Widget,
            crate::engine::EngineKind::Expr,
            "coalesce(state_set('runs', 3), metric_set('load', 0.25), 1)",
            serde_json::json!({}),
        );
        ExprEngine.run(&request, &env).unwrap();
        let effects = env.finish();
        assert_eq!(effects.storage.get("runs"), Some(&serde_json::json!(3)));
        assert_eq!(effects.metrics.get("load"), Some(&0.25));
    }

    #[test]
    fn step_budget_stops_long_filter() {
        let env = ExecEnv::new(
            "ext-expr",
            CapabilitySet::new(),
            ResourceLimits::default(),
            BTreeMap::new(),
            BTreeMap::new(),
            CancelHandle::new(),
        )
        .with_step_budget(5);
        let request = ScriptRequest::new(
            crate::engine::ScriptKind::Widget,
            crate::engine::EngineKind::Expr,
            "count(where(tasks, 'status', '==', 'planned'))",
            serde_json::json!({"tasks": tasks()}),
        );
        let error = ExprEngine.run(&request, &env).unwrap_err();
        assert!(matches!(
            error,
            ExtensionError::ResourceLimit { kind: crate::error::LimitKind::CpuTime, .. }
        ));
    }

    #[test]
    fn cancelled_run_stops() {
        let cancel = CancelHandle::new();
        let env = ExecEnv::new(
            "ext-expr",
            CapabilitySet::new(),
            ResourceLimits::default(),
            BTreeMap::new(),
            BTreeMap::new(),
            cancel.clone(),
        );
        cancel.cancel();
        let request = ScriptRequest::new(
            crate::engine::ScriptKind::Widget,
            crate::engine::EngineKind::Expr,
            "1 + 1",
            serde_json::json!({}),
        );
        assert!(matches!(
            ExprEngine.run(&request, &env),
            Err(ExtensionError::Cancelled)
        ));
    }

    #[test]
    fn memory_limit_is_enforced() {
        let env = ExecEnv::new(
            "ext-expr",
            CapabilitySet::new(),
            ResourceLimits {
                max_memory_bytes: 8,
                max_cpu_time_ms: crate::manifest::MAX_CPU_TIME_MS,
            },
            BTreeMap::new(),
            BTreeMap::new(),
            CancelHandle::new(),
        )
        .without_wall_clock_deadline();
        let request = ScriptRequest::new(
            crate::engine::ScriptKind::Widget,
            crate::engine::EngineKind::Expr,
            "'aaaaaaaaaaaaaaaaaaaaaaaa'",
            serde_json::json!({}),
        );
        assert!(matches!(
            ExprEngine.run(&request, &env),
            Err(ExtensionError::ResourceLimit {
                kind: crate::error::LimitKind::Memory,
                ..
            })
        ));
    }

    #[test]
    fn validate_checks_syntax_without_running() {
        assert!(ExprEngine.validate("1 + 1").is_ok());
        assert!(ExprEngine.validate("{\"a\": 1 + 1, \"b\": a * 2}").is_ok());
        assert!(ExprEngine.validate("1 +").is_err());
        assert!(ExprEngine.validate("{\"a\": 1 +}").is_err());
    }
}
