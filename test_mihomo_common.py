import unittest
from mihomo_common import redact

class RedactionTests(unittest.TestCase):
    def test_quoted_multiword_secrets_are_completely_redacted(self):
        for text in ['password: "SYNTHETIC TWO WORD SECRET"','token=\'SYNTHETIC TWO WORD SECRET\'',
                     '"password": "SYNTHETIC TWO WORD SECRET"']:
            value=redact(text)
            for word in ('SYNTHETIC','TWO','WORD','SECRET'):
                self.assertNotIn(word,value)
    def test_protocol_credentials_are_redacted(self):
        for key in ('uuid','private-key','pre-shared-key','client-id','client_key'):
            self.assertNotIn('SYNTHETIC-CREDENTIAL',redact(key+': SYNTHETIC-CREDENTIAL'))
    def test_non_secret_labels_survive(self):
        self.assertEqual(redact('proxy 香港 01 · 67 ms'),'proxy 香港 01 · 67 ms')
