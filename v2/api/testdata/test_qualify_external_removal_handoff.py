import unittest

from qualify_external_removal_handoff import (
    _client_requests,
    _postgres_16,
    _require_clients_preflight,
    _required_client_failures,
)


class QualificationPreflightTest(unittest.TestCase):
    def test_requires_the_postgresql_major_not_a_minor_or_unrelated_number(self):
        for version in ('postgres (PostgreSQL) 16.16 (Homebrew)', 'initdb (PostgreSQL) 16.2'):
            with self.subTest(version=version): self.assertTrue(_postgres_16(version))
        for version in ('postgres (PostgreSQL) 17.16', 'initdb (PostgreSQL) 15.16', 'tool 16.0', ''):
            with self.subTest(version=version): self.assertFalse(_postgres_16(version))

    def test_client_coverage_is_reported_as_requested_only(self):
        self.assertEqual(_client_requests({}), {'CLI': False, 'web': False, 'macOS': False})
        self.assertEqual(_client_requests({'NORN_TEST_CLI_ACTOR_BINDING':'1', 'NORN_TEST_WEB_NODE':'/node',
                                           'NORN_TEST_NATIVE_PROJECT':'/project'}),
                         {'CLI': True, 'web': True, 'macOS': True})
        self.assertFalse(_client_requests({'NORN_TEST_CLI_ACTOR_BINDING':'true'})['CLI'])

    def test_require_clients_preflight_accepts_joined_unfiltered_all_client_run(self):
        environment = {'NORN_TEST_CLI_ACTOR_BINDING':'1', 'NORN_TEST_WEB_NODE':'/node',
                       'NORN_TEST_NATIVE_PROJECT':'/project'}
        self.assertEqual(_require_clients_preflight(True, environment), [])

    def test_require_clients_preflight_rejects_partial_or_filtered_run(self):
        errors = _require_clients_preflight(False, {
            'NORN_TEST_CLI_ACTOR_BINDING':'1',
            'NORN_TEST_QUALIFICATION_FILTER':'TestEtcdFleetTargetRoutesEtcd',
        })
        self.assertTrue(any('--joined-compositions' in error for error in errors))
        self.assertTrue(any('web, macOS' in error for error in errors))
        self.assertTrue(any('NORN_TEST_QUALIFICATION_FILTER' in error for error in errors))

    def test_require_clients_accepts_explicit_passes_for_all_six_subtests(self):
        subtests = (
            'cli_lifecycle_actor_retry', 'cli_target_registration_actor_retry',
            'web_lifecycle_actor_retry', 'web_target_registration_actor_retry',
            'macos_lifecycle_actor_retry', 'macos_target_registration_actor_retry',
        )
        output = '\n'.join(
            f'    --- PASS: TestEtcdFleetTargetRoutesEtcd/{name} (0.01s)'
            for name in subtests
        )
        self.assertEqual(_required_client_failures(output), ['shared terminal read: missing result'])
        shared = ('TestEtcdFleetTargetRoutesEtcd/python_worker_pinned_tls_and_loopback_broker/'
                  'synthetic_refresh-automatic_authority_executor/shared_terminal_readback')
        self.assertEqual(_required_client_failures(output+'\n--- PASS: '+shared), [])
        self.assertEqual(_required_client_failures(output+'\n--- SKIP: '+shared), ['shared terminal read: SKIP'])

    def test_require_clients_rejects_missing_and_skipped_subtests(self):
        output = '\n'.join((
            '    --- PASS: TestEtcdFleetTargetRoutesEtcd/cli_lifecycle_actor_retry (0.01s)',
            '    --- SKIP: TestEtcdFleetTargetRoutesEtcd/cli_target_registration_actor_retry (0.00s)',
        ))
        failures = _required_client_failures(output)
        self.assertIn('CLI cli_target_registration_actor_retry: SKIP', failures)
        self.assertIn('web web_lifecycle_actor_retry: missing result', failures)
        self.assertEqual(len(failures), 6)


if __name__ == '__main__': unittest.main()
