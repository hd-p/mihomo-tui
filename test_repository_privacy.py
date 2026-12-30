"""Publication checks reject hidden metadata and operational artifacts."""
import contextlib
import importlib.util
import io
import json
import subprocess
import tempfile
import unittest
from pathlib import Path

from PIL import Image, PngImagePlugin

spec=importlib.util.spec_from_file_location('privacy',Path(__file__).parent/'scripts/check_repository_privacy.py')
privacy=importlib.util.module_from_spec(spec);spec.loader.exec_module(privacy)


class RepositoryPrivacyTests(unittest.TestCase):
    def setUp(self):
        self.temp=tempfile.TemporaryDirectory();self.addCleanup(self.temp.cleanup)
        self.root=Path(self.temp.name)
        previous=privacy.ROOT;privacy.ROOT=self.root;self.addCleanup(setattr,privacy,'ROOT',previous)
        subprocess.run(['git','init','-q'],cwd=self.root,check=True)

    def check(self):
        subprocess.run(['git','add','-A'],cwd=self.root,check=True)
        with contextlib.redirect_stdout(io.StringIO()) as output:result=privacy.main()
        return result,output.getvalue()

    def test_rejects_raw_capture_and_concrete_private_address(self):
        (self.root/'README.md').write_text('Server: 192.168.50.5')
        (self.root/'native-trace.json').write_text('{}')
        result,message=self.check()
        self.assertEqual(result,1)
        self.assertIn('concrete private network address',message)
        self.assertIn('private operational artifact',message)
        self.assertNotIn('192.168.50.5',message)

    def test_rejects_even_approved_image_with_hidden_metadata(self):
        folder=self.root/'design/public-preview';folder.mkdir(parents=True)
        metadata=PngImagePlugin.PngInfo();metadata.add_text('Description','private device information')
        Image.new('RGB',(2,2)).save(folder/'home.png',pnginfo=metadata)
        result,message=self.check()
        self.assertEqual(result,1);self.assertIn('hidden image metadata',message)

    def test_accepts_synthetic_fixture_and_clean_image(self):
        folder=self.root/'design/public-preview';folder.mkdir(parents=True)
        Image.new('RGB',(2,2)).save(folder/'home.png')
        sample={'origin':'Synthetic demonstration; no device, account or network data',
                'all_nodes':[{'name':'香港·演示A','type':'Trojan'}]}
        (folder/'fixture.json').write_text(json.dumps(sample))
        (self.root/'README.md').write_text('Local API: 127.0.0.1. Documentation: 192.0.2.1.')
        result,_=self.check();self.assertEqual(result,0)


if __name__=='__main__':unittest.main()
