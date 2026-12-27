'use client';

import { useEffect, useId, useState } from 'react';
import { actionClass } from '@/design-system';
import {
  safeElicitationURL,
  type ACPElicitation,
  type ACPElicitationResult,
  type ElicitationField,
  type ElicitationValue,
} from '@/lib/acp-elicitation';

interface FieldProps {
  name: string;
  field: ElicitationField;
  value?: ElicitationValue;
  required: boolean;
  onChange: (value: ElicitationValue | undefined) => void;
}

const inputClass = 'w-full rounded border border-gray-300 bg-white px-2 py-1 dark:border-gray-600 dark:bg-gray-900';

function FormField({ name, field, value, required, onChange }: FieldProps) {
  const id = useId();
  const title = field.title || name;
  const description = field.description && <p id={id + '-description'} className="text-sm">{field.description}</p>;
  if (field.type === 'array') {
    const choices = field.items?.anyOf ?? field.items?.enum?.map(value => ({ const: value, title: value })) ?? [];
    const selected = Array.isArray(value) ? value : [];
    return (
      <fieldset className="space-y-1" aria-describedby={description ? id + '-description' : undefined}>
        <legend className="font-medium">{title}</legend>
        {description}
        {choices.map(choice => (
          <label key={choice.const} className="flex items-center gap-2">
            <input
              type="checkbox"
              checked={selected.includes(choice.const)}
              onChange={event => onChange(event.target.checked
                ? [...selected, choice.const]
                : selected.filter(item => item !== choice.const))}
            />
            {choice.title || choice.const}
          </label>
        ))}
      </fieldset>
    );
  }

  const choices = field.oneOf ?? field.enum?.map(value => ({ const: value, title: value }));
  const common = { id, required, className: inputClass, 'aria-describedby': description ? id + '-description' : undefined };
  const numeric = field.type === 'number' || field.type === 'integer';
  return (
    <div className="space-y-1">
      <label htmlFor={id} className="font-medium">{title}</label>
      {description}
      {choices ? (
        <select {...common} value={value === undefined ? '' : choices.findIndex(choice => choice.const === value)}
          onChange={event => {
            const index = event.currentTarget.value;
            onChange(index === '' ? undefined : choices[Number(index)]?.const);
          }}>
          <option value="">選択してください</option>
          {choices.map((choice, index) => <option key={choice.const} value={index}>{choice.title || choice.const}</option>)}
        </select>
      ) : field.type === 'boolean' ? (
        <select {...common} value={value === undefined ? '' : String(value)}
          onChange={event => onChange(event.target.value === '' ? undefined : event.target.value === 'true')}>
          <option value="">選択してください</option>
          <option value="true">はい</option>
          <option value="false">いいえ</option>
        </select>
      ) : (
        <input
          {...common}
          type={numeric ? 'number' : field.format === 'email' ? 'email' : field.format === 'uri' ? 'url' : field.format === 'date' ? 'date' : 'text'}
          value={typeof value === 'string' || typeof value === 'number' ? value : ''}
          min={field.minimum}
          max={field.maximum}
          step={field.type === 'integer' ? 1 : 'any'}
          minLength={field.minLength}
          maxLength={field.maxLength}
          onChange={event => {
            const input = event.currentTarget;
            onChange(numeric ? (Number.isFinite(input.valueAsNumber) ? input.valueAsNumber : undefined) : input.value);
          }}
        />
      )}
    </div>
  );
}

export function ACPElicitationCard({ request, owner, onReply }: {
  request: ACPElicitation;
  owner?: string;
  onReply: (result: ACPElicitationResult) => Promise<void>;
}) {
  const titleId = useId();
  const fields = request.requestedSchema?.properties;
  const required = request.requestedSchema?.required ?? [];
  const [values, setValues] = useState<Record<string, ElicitationValue | undefined>>(() => Object.fromEntries(
    Object.entries(fields ?? {}).map(([name, field]) => [name, field.default]),
  ));
  const [sending, setSending] = useState(false);
  const [error, setError] = useState('');
  const expiration = Date.parse(request.expiresAt);
  const [expired, setExpired] = useState(() => !(expiration > Date.now()));

  useEffect(() => {
    const timer = setTimeout(() => setExpired(true), Math.max(0, expiration - Date.now()));
    return () => clearTimeout(timer);
  }, [expiration]);

  if (expired) return null;

  async function reply(result: ACPElicitationResult) {
    if (sending || Date.now() >= expiration) return;
    setSending(true);
    setError('');
    try {
      await onReply(result);
    } catch {
      setError('応答が受理されませんでした。入力内容を確認して再試行してください。');
    } finally {
      setSending(false);
    }
  }

  const url = safeElicitationURL(request.url);
  const isForm = request.mode === 'form';
  return (
    <section aria-labelledby={titleId} className="rounded-lg border border-[var(--cc-color-border)] bg-[var(--cc-color-surface)] p-3 text-[var(--cc-color-text)]">
      <h2 id={titleId} className="font-semibold">{isForm ? 'エージェントからの入力依頼' : '外部サイトでの承認'}</h2>
      {owner && <p className="break-all">{owner}</p>}
      <p className="my-2 break-words whitespace-pre-wrap">{request.message}</p>
      <p className="mb-2 text-sm">期限 <time dateTime={request.expiresAt}>{new Date(expiration).toLocaleTimeString()}</time></p>
      <form className="space-y-2" onSubmit={event => {
        event.preventDefault();
        if (!isForm || !fields) return;
        for (const [name, field] of Object.entries(fields)) {
          const value = values[name];
          const count = Array.isArray(value) ? value.length : 0;
          if ((required.includes(name) && value === undefined) ||
              (field.type === 'array' && value !== undefined && (count < (field.minItems ?? 0) || count > (field.maxItems ?? Infinity)))) {
            setError(`${field.title || name}の入力内容を確認してください。`);
            return;
          }
        }
        const content = Object.fromEntries(Object.entries(values).filter(
          (entry): entry is [string, ElicitationValue] => entry[1] !== undefined,
        ));
        void reply({ action: 'accept', content });
      }}>
        {isForm && fields && Object.entries(fields).map(([name, field]) => (
          <FormField key={name} name={name} field={field} required={required.includes(name)}
            value={values[name]} onChange={value => setValues(current => ({ ...current, [name]: value }))} />
        ))}
        {!isForm && url && (
          <div className="space-y-1">
            <p className="break-all">移動先 <strong>{url.host}</strong></p>
            {request.status === 'waiting' && <p role="status">外部サイトでの承認を待っています。</p>}
          </div>
        )}
        {!isForm && !url && request.status === 'pending' && <p role="alert">この URL は開けません。</p>}
        {request.status === 'completed' && <p role="status">外部サイトでの承認が完了しました。</p>}
        {error && <p role="alert">{error}</p>}
        <div className="flex flex-wrap gap-2">
          {isForm && fields && <button type="submit" className={actionClass('primary')} disabled={sending}>回答を送信</button>}
          {!isForm && url && request.status === 'pending' && (
            <button type="button" className={actionClass('primary')} disabled={sending}
              onClick={() => void reply({ action: 'accept' })}>
              同意する
            </button>
          )}
          {!isForm && url && request.status === 'waiting' && (
            <a href={url.href} target="_blank" rel="noreferrer noopener" className={actionClass('primary')}
              onClick={event => {
                if (sending || Date.now() >= expiration) {
                  event.preventDefault();
                }
              }}>
              外部サイトを開く
            </a>
          )}
          {request.status === 'pending' && (
            <button type="button" className={actionClass('secondary')} disabled={sending} onClick={() => void reply({ action: 'decline' })}>辞退</button>
          )}
          <button type="button" className={actionClass('secondary')} disabled={sending} onClick={() => void reply({ action: 'cancel' })}>
            {request.status === 'completed' ? '閉じる' : 'キャンセル'}
          </button>
        </div>
      </form>
    </section>
  );
}
