'use client';

import { ChevronDown, MessageCircleQuestion } from 'lucide-react';
import { useId, useState } from 'react';
import { actionClass } from '@/design-system';
import type { Question } from '../../types/agentapi';

type Answers = Record<string, string | string[]>;

interface AgentQuestionCardProps {
  questions: Question[];
  permission?: boolean;
  onSubmit: (answers: Answers) => Promise<void>;
}

export default function AgentQuestionCard({ questions, permission, onSubmit }: AgentQuestionCardProps) {
  const id = useId();
  const [expanded, setExpanded] = useState(true);
  const [answers, setAnswers] = useState<Answers>({});
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState(false);
  const complete = questions.length > 0 && questions.every((_, index) => Boolean(answers[index]?.length));
  const title = permission ? 'エージェントからの承認依頼' : 'エージェントからの質問';

  async function submit() {
    setError(false);
    setSubmitting(true);
    try {
      await onSubmit(answers);
    } catch {
      setError(true);
      setSubmitting(false);
    }
  }

  return (
    <section aria-label={title} className="rounded-lg border border-[var(--cc-color-border)] bg-[var(--cc-color-surface)] text-[var(--cc-color-text)]">
      <button
        type="button"
        aria-expanded={expanded}
        aria-controls={id}
        onClick={() => setExpanded(value => !value)}
        className={actionClass('quiet', 'w-full !justify-start gap-2 rounded-lg px-3 text-left')}
      >
        <MessageCircleQuestion aria-hidden="true" size={18} className="shrink-0" />
        <span className="flex-1 text-[var(--cc-color-text)]">{title}</span>
        {questions.length > 1 && <span>{questions.length} 件</span>}
        <ChevronDown aria-hidden="true" size={16} className={expanded ? 'rotate-180' : ''} />
      </button>
      <div id={id} hidden={!expanded} className="space-y-3 border-t border-[var(--cc-color-border)] p-3">
        {questions.map((question, index) => (
          <fieldset key={index} disabled={submitting} className="min-w-0 space-y-1.5">
            <legend className="mb-1 break-words text-sm font-semibold">
              {question.header && <span className="block text-xs font-medium text-[var(--cc-color-text-muted)]">{question.header}</span>}
              {question.question}
            </legend>
            {question.multiSelect && <p className="text-xs text-[var(--cc-color-text-muted)]">複数選択できます</p>}
            {question.options.map(option => {
              const value = permission ? option.id ?? option.label : option.label;
              const selected = answers[index];
              const checked = Array.isArray(selected) ? selected.includes(value) : selected === value;
              return (
                <label key={value} className="flex cursor-pointer items-start gap-2 rounded-md border border-[var(--cc-color-border)] p-2.5 text-sm has-[:checked]:border-[var(--cc-color-accent)] has-[:checked]:bg-[var(--cc-color-accent-soft)] hover:bg-[var(--cc-color-surface-subtle)]">
                  <input
                    type={question.multiSelect ? 'checkbox' : 'radio'}
                    name={`${id}-${index}`}
                    checked={checked}
                    onChange={event => {
                      const checked = event.target.checked;
                      setAnswers(previous => {
                        if (!question.multiSelect) return { ...previous, [index]: value };
                        const values = (previous[index] as string[] | undefined) ?? [];
                        return { ...previous, [index]: checked ? [...values, value] : values.filter(item => item !== value) };
                      });
                    }}
                    className="mt-0.5 h-4 w-4 shrink-0 accent-[var(--cc-color-accent)]"
                  />
                  <span className="min-w-0 break-words">
                    <span className="font-medium">{option.label}</span>
                    {option.description && <span className="mt-0.5 block text-xs text-[var(--cc-color-text-muted)]">{option.description}</span>}
                  </span>
                </label>
              );
            })}
          </fieldset>
        ))}
        {error && <p role="alert" className="text-sm text-[var(--cc-color-danger)]">回答を送信できませんでした。もう一度お試しください。</p>}
        <div className="flex justify-end">
          <button type="button" disabled={!complete || submitting} onClick={submit} className={actionClass('primary')}>
            {submitting ? '送信中…' : '回答を送信'}
          </button>
        </div>
      </div>
    </section>
  );
}
