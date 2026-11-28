// SchemaForm：按插件 config.schema.json 自动生成中文友好的配置表单（可复用）。
// 特性：title=标签、description=灰色说明、required=红星、default 预填、
// x-secret=密码框（显示/隐藏）、x-ui:textarea|code=多行、enum=下拉、
// number/integer=数字、boolean=开关、object/array=高级 JSON 文本框（语法校验）、
// 无 properties 的空 schema → 提示 + 通用 JSON 兜底。
import { useEffect, useId, useRef, useState } from 'react';
import type { JsonSchema, JsonSchemaField } from '../api/types';

export interface SchemaFormProps {
  /** 插件的 config.schema（可含中文 title/description、required、x-secret、x-ui、enum、default）。 */
  schema: JsonSchema;
  /** 当前配置对象（受控）。 */
  value: Record<string, unknown>;
  /** 配置变化回调；输出即为最终 config 对象（object/array 字段是解析后的 JSON 值）。 */
  onChange: (value: Record<string, unknown>) => void;
}

/** 判空（required 校验）：undefined / null / 全空白字符串为空；0 与 false 不算。 */
function isEmptyValue(v: unknown): boolean {
  return v === undefined || v === null || (typeof v === 'string' && v.trim() === '');
}

/** 字段生效值：显式值优先，其次 default。 */
function effectiveValue(value: Record<string, unknown>, field: JsonSchemaField | undefined, key: string): unknown {
  if (value[key] !== undefined) return value[key];
  return field?.default;
}

/** 对象/数组字段 → 缩进 JSON 文本（无值时按 default 或空壳初始化）。 */
function jsonTextOf(field: JsonSchemaField, v: unknown): string {
  const seed =
    v !== undefined ? v : field.default !== undefined ? field.default : field.type === 'array' ? [] : {};
  try {
    return JSON.stringify(seed, null, 2) ?? String(seed);
  } catch {
    return String(seed);
  }
}

/** 复制 value 并移除指定键。 */
function withoutKey(value: Record<string, unknown>, key: string): Record<string, unknown> {
  if (!(key in value)) return value;
  const out = { ...value };
  delete out[key];
  return out;
}

/** 应用字段默认值：只补缺失键，不覆盖已有值；无变化时原样返回。 */
export function applyDefaults(schema: JsonSchema, value: Record<string, unknown>): Record<string, unknown> {
  const props = schema.properties ?? {};
  let out: Record<string, unknown> | null = null;
  for (const [key, field] of Object.entries(props)) {
    if (value[key] === undefined && field.default !== undefined) {
      out = out ?? { ...value };
      out[key] = field.default;
    }
  }
  return out ?? value;
}

/** 顶层校验：required 缺失项的中文错误列表（供表单汇总与提交前校验共用）。 */
export function validateSchemaValue(schema: JsonSchema, value: Record<string, unknown>): string[] {
  const errors: string[] = [];
  for (const key of schema.required ?? []) {
    const label = schema.properties?.[key]?.title ?? key;
    if (isEmptyValue(effectiveValue(value, schema.properties?.[key], key))) {
      errors.push(`「${label}」为必填项`);
    }
  }
  return errors;
}

/** 无 properties 的插件：通用 JSON textarea 兜底（编辑整个 config 对象）。 */
function GenericJsonFallback({
  value,
  onChange,
}: {
  value: Record<string, unknown>;
  onChange: (v: Record<string, unknown>) => void;
}) {
  const uid = useId();
  const [text, setText] = useState(() => JSON.stringify(value ?? {}, null, 2));
  const [err, setErr] = useState('');

  function handleText(next: string) {
    setText(next);
    try {
      const parsed: unknown = JSON.parse(next);
      if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) {
        setErr('必须是 JSON 对象（键值对），不能是数组或标量');
        return;
      }
      setErr('');
      onChange(parsed as Record<string, unknown>);
    } catch (e) {
      setErr(e instanceof Error ? e.message : String(e));
    }
  }

  return (
    <div className="sf">
      <div className="alert info">该插件无固定配置项，可直接用下方「高级 JSON」写任意配置。</div>
      <div className={'sf-field' + (err ? ' invalid' : '')}>
        <label htmlFor={uid}>配置 JSON</label>
        <textarea
          id={uid}
          rows={10}
          spellCheck={false}
          value={text}
          onChange={(e) => handleText(e.target.value)}
        />
        {err && <div className="sf-err">JSON 语法错误：{err}</div>}
      </div>
    </div>
  );
}

export default function SchemaForm({ schema, value, onChange }: SchemaFormProps) {
  const uid = useId();
  const props = schema.properties ?? {};
  const keys = Object.keys(props);
  const requiredSet = new Set(schema.required ?? []);

  // 显示/隐藏密码、数字框草稿、JSON 文本草稿与语法错误（仅 UI 局部状态）。
  const [revealed, setRevealed] = useState<Record<string, boolean>>({});
  const [numTexts, setNumTexts] = useState<Record<string, string>>(() => {
    const init: Record<string, string> = {};
    for (const [key, field] of Object.entries(props)) {
      const t = field.type ?? 'string';
      if (t === 'number' || t === 'integer') {
        const v = effectiveValue(value, field, key);
        init[key] = v === undefined || v === null ? '' : String(v);
      }
    }
    return init;
  });
  const [jsonTexts, setJsonTexts] = useState<Record<string, string>>(() => {
    const init: Record<string, string> = {};
    for (const [key, field] of Object.entries(props)) {
      const t = field.type ?? 'string';
      if (t === 'object' || t === 'array') init[key] = jsonTextOf(field, value[key]);
    }
    return init;
  });
  const [jsonErrs, setJsonErrs] = useState<Record<string, string>>({});

  // 默认值预填：schema 首次生效时把 default 补进 value（不覆盖已有值）。
  const appliedSchema = useRef<JsonSchema | null>(null);
  useEffect(() => {
    if (appliedSchema.current === schema) return;
    appliedSchema.current = schema;
    const merged = applyDefaults(schema, value);
    if (merged !== value && JSON.stringify(merged) !== JSON.stringify(value)) {
      onChange(merged);
    }
  }, [schema, value, onChange]);

  // 空 schema → 通用 JSON 兜底。
  if (keys.length === 0) {
    return <GenericJsonFallback value={value} onChange={onChange} />;
  }

  function setValue(key: string, v: unknown) {
    if (v === undefined) onChange(withoutKey(value, key));
    else onChange({ ...value, [key]: v });
  }

  function fieldError(key: string, field: JsonSchemaField): string {
    const jerr = jsonErrs[key];
    if (jerr) return 'JSON 语法错误：' + jerr;
    if (requiredSet.has(key) && isEmptyValue(effectiveValue(value, field, key))) {
      return '必填项不能为空';
    }
    return '';
  }

  const summary: string[] = [];
  for (const key of keys) {
    const label = props[key].title ?? key;
    if (jsonErrs[key]) summary.push(`「${label}」的 JSON 语法错误`);
    else if (requiredSet.has(key) && isEmptyValue(effectiveValue(value, props[key], key))) {
      summary.push(`「${label}」为必填项`);
    }
  }
  // required 里可能有 properties 之外的键（防御）。
  for (const key of schema.required ?? []) {
    if (!(key in props) && isEmptyValue(value[key])) summary.push(`「${key}」为必填项`);
  }

  function renderControl(key: string, field: JsonSchemaField) {
    const type = field.type ?? 'string';
    const shown = effectiveValue(value, field, key);
    const hasEnum = Array.isArray(field.enum) && field.enum.length > 0;

    // 枚举 → 下拉（任意标量类型）。
    if (hasEnum) {
      return (
        <select
          id={uid + '-' + key}
          value={shown === undefined || shown === null ? '' : String(shown)}
          onChange={(e) => {
            const raw = e.target.value;
            if (raw === '') {
              setValue(key, undefined);
              return;
            }
            const hit = (field.enum ?? []).find((opt) => String(opt) === raw);
            setValue(key, hit !== undefined ? hit : raw);
          }}
        >
          <option value="">
            {requiredSet.has(key) ? '请选择…' : '（不设置）'}
          </option>
          {(field.enum ?? []).map((opt) => (
            <option key={String(opt)} value={String(opt)}>
              {String(opt)}
            </option>
          ))}
        </select>
      );
    }

    if (type === 'boolean') {
      return (
        <div className="sf-check">
          <input
            id={uid + '-' + key}
            type="checkbox"
            checked={shown === undefined || shown === null ? false : Boolean(shown)}
            onChange={(e) => setValue(key, e.target.checked)}
          />
          <label htmlFor={uid + '-' + key} className="sf-check-label">
            {shown ? '已开启' : '已关闭'}
          </label>
        </div>
      );
    }

    if (type === 'number' || type === 'integer') {
      return (
        <input
          id={uid + '-' + key}
          type="number"
          step={type === 'integer' ? 1 : 'any'}
          value={numTexts[key] ?? ''}
          onChange={(e) => {
            const text = e.target.value;
            setNumTexts({ ...numTexts, [key]: text });
            if (text.trim() === '') {
              setValue(key, undefined);
              return;
            }
            const n = Number(text);
            if (Number.isFinite(n)) setValue(key, type === 'integer' ? Math.trunc(n) : n);
          }}
        />
      );
    }

    if (type === 'object' || type === 'array') {
      return (
        <div className="sf-json-wrap">
          <textarea
            id={uid + '-' + key}
            rows={field['x-ui'] === 'code' ? 8 : 5}
            spellCheck={false}
            value={jsonTexts[key] ?? ''}
            onChange={(e) => {
              const text = e.target.value;
              setJsonTexts({ ...jsonTexts, [key]: text });
              try {
                const parsed: unknown = JSON.parse(text);
                const expectArray = type === 'array';
                if (expectArray ? !Array.isArray(parsed) : typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) {
                  setJsonErrs({ ...jsonErrs, [key]: expectArray ? '必须是 JSON 数组' : '必须是 JSON 对象' });
                  return;
                }
                const errs = { ...jsonErrs };
                delete errs[key];
                setJsonErrs(errs);
                setValue(key, parsed);
              } catch (e) {
                setJsonErrs({ ...jsonErrs, [key]: e instanceof Error ? e.message : String(e) });
              }
            }}
          />
          <span className="sf-tag">高级 JSON</span>
        </div>
      );
    }

    // string：x-secret → 密码框；x-ui:textarea|code → 多行；其余 → 单行输入。
    if (field['x-secret']) {
      return (
        <div className="sf-secret">
          <input
            id={uid + '-' + key}
            type={revealed[key] ? 'text' : 'password'}
            autoComplete="off"
            value={shown === undefined || shown === null ? '' : String(shown)}
            onChange={(e) => setValue(key, e.target.value)}
          />
          <button
            type="button"
            className="mini"
            onClick={() => setRevealed({ ...revealed, [key]: !revealed[key] })}
          >
            {revealed[key] ? '隐藏' : '显示'}
          </button>
        </div>
      );
    }

    if (field['x-ui'] === 'textarea' || field['x-ui'] === 'code') {
      return (
        <textarea
          id={uid + '-' + key}
          rows={field['x-ui'] === 'code' ? 8 : 4}
          spellCheck={false}
          value={shown === undefined || shown === null ? '' : String(shown)}
          onChange={(e) => setValue(key, e.target.value)}
        />
      );
    }

    return (
      <input
        id={uid + '-' + key}
        type="text"
        value={shown === undefined || shown === null ? '' : String(shown)}
        onChange={(e) => setValue(key, e.target.value)}
      />
    );
  }

  return (
    <div className="sf">
      {summary.length > 0 && (
        <div className="sf-summary">
          <b>还有 {summary.length} 项需要处理：</b>
          {summary.join('、')}
        </div>
      )}
      {keys.map((key) => {
        const field = props[key];
        const required = requiredSet.has(key);
        const err = fieldError(key, field);
        return (
          <div key={key} className={'sf-field' + (err ? ' invalid' : '')}>
            <label htmlFor={uid + '-' + key}>
              {field.title || key}
              {required && (
                <span className="sf-req" title="必填">
                  *
                </span>
              )}
            </label>
            {field.description && <div className="sf-desc">{field.description}</div>}
            {renderControl(key, field)}
            {err && <div className="sf-err">{err}</div>}
          </div>
        );
      })}
    </div>
  );
}
