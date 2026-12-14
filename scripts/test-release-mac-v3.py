"""No UI or publication. Exercise both branches of the local release gate."""
from pathlib import Path
import runpy
import unittest
from unittest.mock import Mock

release = runpy.run_path(str(Path(__file__).with_name('release-mac-v3.py')))
gate = release['gate']
validate = release['validate']


def receipt(**changes):
    start = dict(source='paired_receiver', conditions=dict(profile='dictation', paste='true', auto_enter='false'))
    end = dict(outcome='matched', matched_single_new_row=True, end_reason='field_settled',
               characters=4, history_delta=1, new_rows=1, new_row_receipts=1,
               return_events=0, received_ns=12, stop_ns=10)
    return [(start, {**end, **changes})]


class ReleaseGate(unittest.TestCase):
    def test_publish_only_after_both(self):
        events = []
        gate(lambda visible: events.append(visible), lambda: events.append('publish'))
        self.assertEqual(events, [False, True, 'publish'])

    def test_either_panel_failure_blocks_publication(self):
        fake = receipt()
        fake[0][0]['source'] = 'logic_fixture'
        previous = receipt()
        previous[0][0]['conditions']['profile'] = 'accurate'
        for failed in (False, True):
            for bad in ([], fake, previous, receipt()*2, receipt(outcome='no_receipt'), receipt(characters=0),
                        receipt(new_rows=2), receipt(new_row_receipts=0), receipt(return_events=1),
                        receipt(end_reason='operator_ended'), receipt(received_ns=1),
                        receipt(outcome='text_mismatch'), receipt(matched_single_new_row=False)):
                with self.subTest(visible=failed, receipt=bad):
                    publish = Mock()
                    with self.assertRaises(RuntimeError):
                        gate(lambda visible: validate(bad if visible == failed else receipt()), publish)
                    publish.assert_not_called()

    def test_timeout_cannot_publish(self):
        publish = Mock()
        with self.assertRaises(TimeoutError):
            gate(Mock(side_effect=TimeoutError()), publish)
        publish.assert_not_called()


if __name__ == '__main__':
    unittest.main()
