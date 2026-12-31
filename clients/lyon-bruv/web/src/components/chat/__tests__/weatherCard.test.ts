import { expect, it } from 'vitest';
import { weatherSummary } from '../WeatherCard';

it('recognizes complete weather blocks and bilingual summaries, leaving other Markdown intact', () => {
  expect(weatherSummary('Bring a coat.\n```weather\n{"location":"Boston","current":32,"unit":"F","high":38,"low":26,"condition":"Snow","advisory":"Ice"}\n```'))
    .toMatchObject({ summary: 'Bring a coat.', current: '32°F', high: '38°F', advisory: 'Ice' });
  expect(weatherSummary('**城市**：北京，气温：-2℃，天气：晴，最高：5，最低：-4，建议：保暖')).toMatchObject({ low: '-4°C', location: '北京' });
  expect(weatherSummary('```json\n{"temperature":2}\n```')).toBeUndefined();
  expect(weatherSummary('Weather: **Boston** high 10')).toBeUndefined();
});
