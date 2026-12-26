import importlib.util
import io
import tempfile
import unittest
import wave
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from fastapi.testclient import TestClient

spec = importlib.util.spec_from_file_location('server', Path(__file__).with_name('server.py'))
server = importlib.util.module_from_spec(spec)
spec.loader.exec_module(server)


class SidecarTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.enterContext(patch.object(server, 'ROOT', self.root))
        self.enterContext(patch.object(server, 'loaded', {}))
        self.client = self.enterContext(TestClient(server.app))
        self.weights = self.root / (server.KOKORO + '.tar.bz2')
        self.weights.write_bytes(b'weights')
        self.engine = SimpleNamespace(num_speakers=59)
        self.loader_original = server.load_engine
        self.loader = self.enterContext(patch.object(server, 'load_engine', return_value=('kokoro', self.engine, 'cpu')))

    def test_voices(self):
        data = self.client.get('/v1/audio/voices').json()
        self.assertEqual(data['num_speakers'], 59)
        self.assertEqual([(v['id'], v['name']) for v in data['voices'][-1:]], [('58', 'zm_009')])
        for voice, sid in [('af_maple', 0), ('3', 3), ('zf_001', 3), ('zf_099', 57),
                           ('zm_009', 58), ('zm_100', 102), ('alloy', 3), ('', 3)]:
            self.assertEqual(server.speaker_id(voice, 'zh', 103), sid)
        self.assertEqual(server.speaker_id('', 'en-US', 103), 0)
        for voice in ('59', 'zm_010', '-1', 'nova'):
            r = self.client.post('/v1/audio/speech', json=dict(model='kokoro-zh', input='hello', voice=voice))
            self.assertEqual(r.status_code, 400)
            self.assertEqual(r.json()['error']['code'], 'INVALID_VOICE')

    def test_health(self):
        models = self.client.get('/health').json()['models']
        self.assertEqual(set(models), set(server.MODELS))
        self.assertFalse(models['whisper-tiny']['installed'])
        info = models['kokoro-zh']
        self.assertTrue(info['installed'] and info['loadable'])
        self.assertEqual(info['execution_provider'], 'cpu')
        self.weights.write_bytes(b'new weights')
        self.assertNotEqual(info['loaded_generation'], server.health()['models']['kokoro-zh']['loaded_generation'])
        self.weights.unlink()
        self.assertFalse(server.health()['models']['kokoro-zh']['loadable'])
        self.assertEqual(self.client.get('/v1/audio/voices').status_code, 503)

    def test_pcm_and_failures(self):
        buf = io.BytesIO()
        with wave.open(buf, 'wb') as wav:
            wav.setparams((1, 2, 16000, 0, 'NONE', 'NONE'))
            wav.writeframes(b'\x00\x80\x00\x40')
        with patch.object(server, 'ffmpeg', side_effect=AssertionError):
            self.assertEqual(server.decode_audio(buf.getvalue()).tolist(), [-1, .5])
            streaming = buf.getvalue()[:40] + b'\xff' * 4 + buf.getvalue()[44:]
            self.assertEqual(server.decode_audio(streaming).tolist(), [-1, .5])
            for raw, status, code in [(b'', 422, 'EMPTY_AUDIO'), (buf.getvalue()[:-1], 400, 'INVALID_AUDIO'),
                                      (buf.getvalue(), 503, 'MODEL_NOT_FOUND')]:
                r = self.client.post('/v1/audio/transcriptions', files={'file': ('clip.wav', raw)},
                                     data={'model': 'whisper-tiny'})
                self.assertEqual((r.status_code, r.json()['error']['code']), (status, code))

    def test_provider_fallback(self):
        with patch.object(server, 'cuda_available', return_value=True), \
                patch.object(server, 'synthesizer', side_effect=[RuntimeError(), self.engine]) as build, \
                patch.dict(server.os.environ, SHERPA_PROVIDER='auto'):
            _, engine, device = self.loader_original('kokoro-zh', None, 'rev')
            self.assertEqual((engine, device), (self.engine, 'cpu'))
            self.assertEqual([args.args[1] for args in build.call_args_list], ['cuda', 'cpu'])

    def test_limits_and_busy(self):
        r = self.client.post('/v1/audio/transcriptions', content=b'x',
                             headers={'content-length': str(27 << 20)})
        self.assertEqual((r.status_code, r.json()['error']['code']), (413, 'PAYLOAD_TOO_LARGE'))
        with patch.object(server, 'lock') as lock:
            lock.acquire.return_value = False
            r = self.client.get('/v1/audio/voices')
            self.assertEqual((r.status_code, r.json()['error']['code']), (503, 'SIDECAR_BUSY'))
