import { useEffect, useId, useRef, useState } from 'react';
import type { PolicyDocument } from '../../api/types';
import { Callout } from '../../components/Misc';
import { parsePolicyJson, serializePolicy } from '../../lib/policy';
import type { StructuralIssue } from '../../lib/policy';
import { VisualPolicyEditor } from './VisualPolicyEditor';
import type { ConnectionOption } from './VisualPolicyEditor';

/**
 * Visual editor and JSON editor for one policy document, kept in sync:
 * - visual edits re-serialize the JSON text;
 * - JSON edits that parse and pass structural checks update the document (and the visual view);
 * - while the JSON is invalid the visual editor is read-only and the issues are listed.
 */
export function PolicyEditor({
  value,
  onChange,
  connections,
  onJsonValidityChange,
}: {
  value: PolicyDocument;
  onChange: (doc: PolicyDocument) => void;
  connections: ConnectionOption[];
  onJsonValidityChange?: (valid: boolean) => void;
}) {
  const [text, setText] = useState(() => serializePolicy(value));
  const [issues, setIssues] = useState<StructuralIssue[]>([]);
  const fromText = useRef<PolicyDocument | null>(null);
  const jsonId = useId();
  const issuesId = useId();

  // Visual (or external) change → refresh JSON text. Skip echoes of our own JSON edits so the
  // user's formatting and cursor position are preserved while typing.
  useEffect(() => {
    if (value !== fromText.current) {
      setText(serializePolicy(value));
      setIssues([]);
    }
  }, [value]);

  useEffect(() => {
    onJsonValidityChange?.(issues.length === 0);
  }, [issues, onJsonValidityChange]);

  const onText = (t: string) => {
    setText(t);
    const r = parsePolicyJson(t);
    if (r.ok) {
      setIssues([]);
      fromText.current = r.doc;
      onChange(r.doc);
    } else {
      setIssues(r.issues);
    }
  };

  const jsonInvalid = issues.length > 0;

  return (
    <div className="policy-editor">
      <section className="policy-editor__pane" aria-labelledby={`${jsonId}-v`}>
        <h2 id={`${jsonId}-v`}>Visual editor</h2>
        {jsonInvalid && <Callout tone="warning">The JSON has errors. Fix them to continue editing visually.</Callout>}
        <VisualPolicyEditor doc={value} onChange={onChange} connections={connections} disabled={jsonInvalid} />
      </section>
      <section className="policy-editor__pane" aria-labelledby={`${jsonId}-j`}>
        <h2 id={`${jsonId}-j`}>JSON editor</h2>
        <label htmlFor={jsonId} className="field__label">
          Policy document (JSON)
        </label>
        <textarea
          id={jsonId}
          className="input textarea mono-input json-editor"
          spellCheck={false}
          autoCapitalize="off"
          autoCorrect="off"
          rows={30}
          value={text}
          aria-invalid={jsonInvalid || undefined}
          aria-describedby={jsonInvalid ? issuesId : undefined}
          onChange={(e) => onText(e.target.value)}
        />
        {jsonInvalid && (
          <ul id={issuesId} className="field__error issue-list" role="alert">
            {issues.map((i, n) => (
              <li key={n}>
                <code>{i.path}</code>: {i.message}
              </li>
            ))}
          </ul>
        )}
      </section>
    </div>
  );
}
