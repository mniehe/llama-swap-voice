# Recording curation

This glossary describes how recording curation is intended to work. It
includes concepts and workflows the service does not yet support.

For current behaviour, see [recording storage and retention](docs/recordings.md)
and the [recordings API](docs/api.md#recordings).

## Language

### Recordings and retention

**Recording**:
Audio from one transcription request, together with its **original transcript**
and any **annotations**.

**Annotation**:
A judgement or description a reviewer adds to a **recording**, such as a
transcript assessment, a **speaker assignment**, a **tag** or a note.
Renaming a shared **speaker profile** or **tag** is not an annotation.

**Keep**:
Protect a **recording** from automatic removal, whether or not anyone has
checked the transcript. A reviewer can keep a recording without annotating it.

**Kept recording**:
A **recording** protected from both expiry and eviction to make room for new
recordings. It can still be deliberately deleted.

**Temporary recording**:
A **recording** eligible for automatic removal because of its age or storage
pressure. It can still have **annotations**.

**Release**:
Make a **kept recording** temporary without erasing its **annotations** or
resetting its age.
_Avoid_: Delete, discard

**Delete a recording**:
Permanently remove the **recording**, including its audio, transcripts and
**annotations**. This leaves the **speaker profiles** intact.

### Transcription

**Original transcript**:
The recogniser's output for a **recording**. A **correction** never replaces
this evidence of what the recogniser produced.

**Transcription validation**:
A reviewer's assessment of whether the **original transcript** matches what
was said. Its states are **unverified**, **accepted** and **corrected**.
_Avoid_: Reviewed, kept

**Unverified**:
No reviewer has confirmed or corrected the **original transcript**. The
absence of a **correction** does not establish accuracy.

**Accepted**:
A reviewer has confirmed the **original transcript** as accurate.

**Corrected**:
A reviewer has supplied a **correction** to the **original transcript**.

**Correction**:
A reviewer's replacement text for an inaccurate **original transcript**.
An explicitly empty correction means **non-speech**.

**Non-speech**:
A classification indicating that nobody spoke in the **recording**.
For **non-speech**, a reviewer can accept an empty **original transcript**
or correct a non-empty one to empty text.

### Speakers and classification

**Speaker**:
A person who speaks in a **recording**.

**Speaker profile**:
The named identity used to refer to the same **speaker** across recordings.
Renaming the profile changes the displayed name, not the person's identity.
_Avoid_: User account, voice

**Speaker assignment**:
A link between a **recording** and a **speaker profile**. It identifies a
speaker present in the recording, not which words that person said.

**High-quality voice sample**:
A **recording** a reviewer considers a good example of its sole assigned
**speaker**'s voice. The judgement concerns that person's recorded voice,
not the accuracy of the **original transcript**.

**Voice**:
A name and a reference clip used to synthesise speech. A **speaker profile**
identifies a person in recorded speech and does not create a synthesis voice.

**Tag**:
A reusable label for classifying **recordings**. The protected **non-speech**
tag describes the audio, not whether the recogniser made an error.

### Working with recordings

**Review**:
The activity of listening to a **recording**, checking its transcript or
annotating it. Opening a recording does not establish transcription accuracy.

**Library**:
The collection of all **kept recordings** and **temporary recordings** that
can be searched and curated together.

**Dataset**:
A set of **recordings** from the **Library** that meet criteria for a
particular purpose, such as evaluating transcription accuracy.

**Selection**:
The specific **recordings** a reviewer chooses for a bulk action, potentially
across several pages. A recording that first matches the filters after
confirmation is not part of that selection.
