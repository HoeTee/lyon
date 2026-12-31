-------------------------- MODULE voice_brain --------------------------
EXTENDS Naturals, Sequences
VARIABLES online, turns
Ids == 1..2
Generations == 1..2
Deadline == 3
InjectGeneration == FALSE
InjectPolicy == FALSE
EmptyTurn == [phase |-> "Idle", age |-> 0, gen |-> 0, receipt |-> 0,
              policy |-> "Default", preparedPolicy |-> [g \in Generations |-> "None"], log |-> <<>>]
Init == online = TRUE /\ turns = [i \in Ids |-> EmptyTurn]

\* Every step counts, including network changes. At the deadline the
\* watchdog surfaces recovery unless this very step resolves detection.
Advance(t) == IF t.phase # "Detected" THEN t
              ELSE IF t.age + 1 = Deadline
                   THEN [t EXCEPT !.phase = "Recovery", !.age = 0]
                   ELSE [t EXCEPT !.age = @ + 1]
Aged == [i \in Ids |-> Advance(turns[i])]
Tick == UNCHANGED online /\ turns' = Aged
DisconnectOrReconnect == online' = ~online /\ turns' = Aged

\* A slot is a turnId. Receipt is the accepted generation for that slot.
\* History snapshots the generation and policy at speech time, not replay time.
Prepare(t, g) == [t EXCEPT !.preparedPolicy[g] = t.policy]
Announce(t, g, u) ==
  /\ online /\ t.preparedPolicy[g] # "None" /\ (InjectGeneration \/ g = t.gen)
  /\ \A k \in DOMAIN t.log : t.log[k].g # g
  /\ IF ~InjectPolicy /\ t.preparedPolicy[g] # t.policy
     THEN u = Prepare(t, g)  \* Reprepare; recheck eligibility next step
     ELSE u = [t EXCEPT !.phase = "Announced",
               !.log = Append(@, [g |-> g, current |-> t.gen,
                                  required |-> t.policy, spoken |-> t.preparedPolicy[g]])]

Action(t, u) ==
  \/ /\ t.phase = "Idle"
     /\ u = [t EXCEPT !.phase = "Detected"]
  \/ /\ t.phase = "Detected"
     /\ u = [t EXCEPT !.phase = "Direct", !.age = 0]
  \/ /\ t.phase = "Detected" /\ online
     /\ u = [t EXCEPT !.phase = "Accepted", !.gen = 1, !.receipt = 1, !.age = 0]
  \/ /\ t.phase = "Accepted" /\ t.receipt = t.gen
     /\ u = [t EXCEPT !.phase = "PromisedSearch"]
  \/ /\ t.phase = "PromisedSearch"  \* BargeIn interrupts the promise, not the task
     /\ u = [t EXCEPT !.phase = "Accepted"]
  \/ /\ online /\ t.gen = 1
     /\ u = [t EXCEPT !.phase = "Accepted", !.gen = 2, !.receipt = 2]
  \/ /\ t.gen > 0 /\ t.policy = "Default"
     /\ u = [t EXCEPT !.policy = "Top1Sentence"]
  \/ \E g \in Generations :
       /\ g <= t.gen
       /\ \/ /\ t.preparedPolicy[g] = "None"  \* Terminal may arrive late or offline
             /\ u = Prepare(t, g)
          \/ Announce(t, g, u)

Step(i) == /\ UNCHANGED online
           /\ Action(turns[i], turns'[i])
           /\ turns' = [Aged EXCEPT ![i] = turns'[i]]
Next == Tick \/ DisconnectOrReconnect \/ (\E i \in Ids : Step(i))
\* Require actual steps while detection is pending (exclude infinite stuttering).
Spec == Init /\ [][Next]_<<online, turns>> /\ WF_<<online, turns>>(Tick)

NoUngroundedPromise == \A i \in Ids : LET t == turns[i] IN
  t.phase = "PromisedSearch" => (t.gen > 0 /\ t.receipt = t.gen)
AtMostOnceAnnouncement == \A i \in Ids : LET h == turns[i].log IN
  \A j,k \in DOMAIN h : h[j].g = h[k].g => j = k
NoStaleGenerationSpeech == \A i \in Ids : LET h == turns[i].log IN
  \A k \in DOMAIN h : h[k].g = h[k].current
SpeechPolicyRespected == \A i \in Ids : LET h == turns[i].log IN
  \A k \in DOMAIN h : h[k].spoken = h[k].required
NoIndefiniteSilentStall == \A i \in Ids :
  turns[i].phase = "Detected" => turns[i].age < Deadline
=============================================================================
