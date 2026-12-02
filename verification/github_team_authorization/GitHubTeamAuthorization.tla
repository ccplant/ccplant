------------------- MODULE GitHubTeamAuthorization -------------------
EXTENDS TLC, FiniteSets

CONSTANTS ExactTeam, WildcardTeam, UnconfiguredTeam,
          UseWildcard, InjectExactWithoutEvidence, AllowWithoutTeam

Teams == {ExactTeam, WildcardTeam, UnconfiguredTeam}
ConfiguredTeams == {ExactTeam, WildcardTeam}

ExactPatternMatches(team) == team = ExactTeam
WildcardPatternMatches(team) == team = WildcardTeam
ConfiguredPatternMatches(team) ==
  ExactPatternMatches(team) \/ WildcardPatternMatches(team)

VARIABLES phase, githubEvidence, exactMembershipEvidence,
          selectedTeams, grantedTeams, authenticated

vars == <<phase, githubEvidence, exactMembershipEvidence,
          selectedTeams, grantedTeams, authenticated>>

Init ==
  /\ phase = "load"
  /\ githubEvidence = {}
  /\ exactMembershipEvidence = {}
  /\ selectedTeams = {}
  /\ grantedTeams = {}
  /\ authenticated = FALSE

\* GitHub is the trust anchor. TLC explores every possible response set.
\* Consistency means the individual exact-membership endpoint reports the
\* same membership as the authenticated user's complete /user/teams list.
LoadGitHubEvidence ==
  /\ phase = "load"
  /\ githubEvidence' \in SUBSET Teams
  /\ exactMembershipEvidence' = githubEvidence' \cap {ExactTeam}
  /\ phase' = "resolve"
  /\ UNCHANGED <<selectedTeams, grantedTeams, authenticated>>

ResolveTeams ==
  /\ phase = "resolve"
  /\ selectedTeams' =
       IF UseWildcard
       THEN {team \in githubEvidence : ConfiguredPatternMatches(team)}
            \cup (IF InjectExactWithoutEvidence THEN {ExactTeam} ELSE {})
       ELSE exactMembershipEvidence
  /\ phase' = "authorize"
  /\ UNCHANGED <<githubEvidence, exactMembershipEvidence,
                  grantedTeams, authenticated>>

Authorize ==
  /\ phase = "authorize"
  /\ grantedTeams' = selectedTeams
  /\ authenticated' = (selectedTeams # {}) \/ AllowWithoutTeam
  /\ phase' = "done"
  /\ UNCHANGED <<githubEvidence, exactMembershipEvidence, selectedTeams>>

Next == LoadGitHubEvidence \/ ResolveTeams \/ Authorize
Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ phase \in {"load", "resolve", "authorize", "done"}
  /\ githubEvidence \subseteq Teams
  /\ exactMembershipEvidence \subseteq {ExactTeam}
  /\ selectedTeams \subseteq Teams
  /\ grantedTeams \subseteq Teams
  /\ authenticated \in BOOLEAN

\* No local configuration entry can manufacture a GitHub membership.
SelectedTeamsHaveGitHubEvidence ==
  phase \in {"authorize", "done"} => selectedTeams \subseteq githubEvidence

\* Only teams matched by configured exact or wildcard rules can be selected.
SelectedTeamsMatchConfiguredRules ==
  phase \in {"authorize", "done"} => selectedTeams \subseteq ConfiguredTeams

\* A granted role/permission always has both identity-provider evidence and a rule.
GrantedAuthorityIsEvidenceBacked ==
  phase = "done" =>
    /\ grantedTeams \subseteq githubEvidence
    /\ grantedTeams \subseteq ConfiguredTeams

\* An empty matched set remains denied unless the explicit escape hatch is on.
EmptyEvidenceFailsClosed ==
  phase = "done" /\ selectedTeams = {} /\ ~AllowWithoutTeam => ~authenticated

\* With consistent GitHub endpoints, filtering the complete list once is
\* equivalent to wildcard results merged with individual exact membership.
WildcardOptimizationMatchesLegacy ==
  phase \in {"authorize", "done"} /\ UseWildcard /\ ~InjectExactWithoutEvidence =>
    selectedTeams =
      {team \in githubEvidence : WildcardPatternMatches(team)}
      \cup exactMembershipEvidence

=======================================================================
