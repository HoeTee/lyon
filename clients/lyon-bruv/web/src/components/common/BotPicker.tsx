import { BOT_HUES, BOT_SHAPES, hueIds, type BotStyle } from '../../utils/botAppearance';
import { getMessages } from '../../i18n';
import { useAppStore } from '../../state/store';
import { AssistantAvatar } from './Avatar';

export function BotPicker({ value, onChange, name, onNameChange, autoFocus }: {
  value: BotStyle;
  onChange: (style: BotStyle) => void;
  name: string;
  onNameChange: (name: string) => void;
  autoFocus?: boolean;
}) {
  const t = getMessages(useAppStore((s) => s.locale)).createAssistant;
  const preview = { is_primary: false, slug: '', profile_json: value };
  const selection = 'rounded-full hover:bg-white/10 aria-pressed:ring-2 aria-pressed:ring-current';
  return (
    <div className="mx-auto flex w-full max-w-[280px] flex-col items-center gap-4">
      <AssistantAvatar bot={preview} size="preview" switchKey={`${value.shape}-${value.hue_id}`} />
      <input
        autoFocus={autoFocus} required aria-label={t.nameLabel} placeholder={t.namePlaceholder}
        value={name} onChange={(e) => onNameChange(e.target.value)}
        className="w-full border-t border-current/10 bg-transparent py-3 text-center text-lg font-medium outline-none placeholder:font-normal placeholder:text-current/50 focus:border-current/40"
      />
      <div role="group" aria-label={t.shape} className="grid w-full grid-cols-5 place-items-center gap-y-2">
        {BOT_SHAPES.map((shape, i) => (
          <button type="button" key={shape} aria-label={shape} aria-pressed={shape === value.shape}
            className={`${selection} grid size-11 place-items-center ${i === 10 ? 'col-start-2' : ''}`}
            onClick={() => onChange({ ...value, shape })}>
            <AssistantAvatar bot={{ ...preview, profile_json: { ...value, shape } }} />
          </button>
        ))}
      </div>
      <div role="group" aria-label={t.color} className="grid w-full grid-cols-6 place-items-center gap-y-2 border-t border-current/10 pt-4">
        {hueIds.map((hue_id) => (
          <button type="button" key={hue_id} aria-label={hue_id} aria-pressed={hue_id === value.hue_id}
            className={`${selection} size-9 p-1`}
            onClick={() => onChange({ ...value, hue_id })}>
            <span className="block size-full rounded-full" style={{ backgroundColor: BOT_HUES[hue_id][1] }} />
          </button>
        ))}
      </div>
    </div>
  );
}
